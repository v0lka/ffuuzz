package autopilotadapter

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"ffuuzz/internal/autopilot"
	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/policy"
	"ffuuzz/internal/autopilot/recon"
	"ffuuzz/internal/endpoint"
	"github.com/google/uuid"
)

// ImportReconInputsAt retains the caller's inventory identity across retries.
// Saved bytes are observed rather than recaptured from mutable recordings.
func ImportReconInputsAt(ctx context.Context, service *autopilot.TaskService, reader contract.ReconMetadataReader, taskID, snapshotID, constraintsRef string, recordingIDs []string, expiresAt time.Time) (string, error) {
	if service == nil || reader == nil || len(recordingIDs) == 0 || len(recordingIDs) > contract.MaxReconRecordings {
		return "", contract.ErrInvalid
	}
	if !canonicalID(snapshotID) {
		return "", contract.ErrInvalid
	}
	if saved, err := service.GetSnapshot(ctx, taskID, snapshotID); err == nil {
		if saved.Kind != "input" || !saved.Available || !saved.ExpiresAt.After(time.Now()) {
			return "", contract.ErrConflict
		}
		var manifest recon.Manifest
		if json.Unmarshal(saved.Content, &manifest) != nil || manifest.TaskID != taskID || manifest.ConstraintsRef != constraintsRef || len(manifest.Recordings) != len(recordingIDs) {
			return "", contract.ErrConflict
		}
		wanted := map[string]bool{}
		for _, id := range recordingIDs {
			wanted[id] = true
		}
		for _, recording := range manifest.Recordings {
			if !wanted[recording.ID] {
				return "", contract.ErrConflict
			}
		}
		return snapshotID, nil
	} else if !errors.Is(err, contract.ErrNotFound) {
		return "", err
	}
	view, err := service.Get(ctx, taskID)
	if err != nil {
		return "", err
	}
	if !view.Document.Task.StartedAt.IsZero() || view.StopRequested || view.Document.Task.State != contract.Planning && view.Document.Task.State != contract.Ready {
		return "", contract.ErrConflict
	}
	constraints, err := service.GetSnapshot(ctx, taskID, constraintsRef)
	if err != nil {
		return "", err
	}
	if constraints.Kind != "constraints" || !constraints.Available || !constraints.ExpiresAt.After(time.Now()) {
		return "", contract.ErrPermission
	}
	scope, err := policy.Parse(constraints.Content)
	if err != nil {
		return "", contract.ErrInvalid
	}
	var metadata contract.ReconMetadata
	var executionRef, executionSHA256 string
	if executionReader, ok := reader.(contract.ReconExecutionReader); ok {
		ref := uuid.NewSHA1(uuid.MustParse(snapshotID), []byte("execution")).String()
		metadata, executionRef, executionSHA256, err = captureAutopilotExecutionAt(ctx, service, executionReader, taskID, snapshotID, ref, constraintsRef, recordingIDs, expiresAt)
		if errors.Is(err, contract.ErrExecutionInputsUnavailable) {
			// A metadata-only inventory can expose coverage gaps without
			// granting replay access to mutable recordings.
			executionRef, executionSHA256 = "", ""
			metadata, err = reader.ReadReconMetadata(ctx, append([]string{}, recordingIDs...))
		}
	} else {
		metadata, err = reader.ReadReconMetadata(ctx, append([]string{}, recordingIDs...))
	}
	if err != nil {
		return "", err
	}
	manifest, err := buildReconManifest(taskID, snapshotID, constraintsRef, recordingIDs, metadata, scope)
	if err != nil {
		return "", err
	}
	manifest.ExecutionRef, manifest.ExecutionSHA256 = executionRef, executionSHA256
	content, err := json.Marshal(manifest)
	if err != nil {
		return "", contract.ErrInvalid
	}
	if err := service.PutSnapshot(ctx, contract.Snapshot{ID: snapshotID, TaskID: taskID, Kind: "input", Content: content, ExpiresAt: expiresAt}); err != nil {
		return "", err
	}
	return snapshotID, nil
}

func buildReconManifest(taskID, snapshotID, constraintsRef string, selected []string, metadata contract.ReconMetadata, scope *policy.Policy) (*recon.Manifest, error) {
	if !canonicalID(taskID) || !canonicalID(snapshotID) || !canonicalID(constraintsRef) || len(selected) == 0 || len(selected) > contract.MaxReconRecordings || len(metadata.Recordings) != len(selected) || len(metadata.Exchanges) > contract.MaxReconExchanges || scope == nil {
		return nil, contract.ErrInvalid
	}
	wanted := map[string]bool{}
	for _, ref := range selected {
		if !canonicalID(ref) || wanted[ref] {
			return nil, contract.ErrInvalid
		}
		wanted[ref] = true
	}
	m := &recon.Manifest{SchemaVersion: 1, TaskID: taskID, ConstraintsRef: constraintsRef, Recordings: []recon.Recording{}, Operations: []recon.Operation{}, Exchanges: []recon.Exchange{}, Gaps: []recon.Gap{}}
	recordings, origins := map[string]int{}, map[string]*url.URL{}
	gaps := map[recon.Gap]bool{}
	gap := func(recordingID, code string) { gaps[recon.Gap{RecordingID: recordingID, Code: code}] = true }
	for _, r := range metadata.Recordings {
		if !wanted[r.ID] || r.EntryCount < 0 || r.Kind != "independent" && r.Kind != "scenario" && r.Kind != "unclassified" {
			return nil, contract.ErrInvalid
		}
		if _, exists := recordings[r.ID]; exists {
			return nil, contract.ErrInvalid
		}
		recordings[r.ID] = len(m.Recordings)
		m.Recordings = append(m.Recordings, recon.Recording{ID: r.ID, Kind: r.Kind, EntryCount: r.EntryCount})
		if r.Kind == "unclassified" {
			gap(r.ID, "unclassified_recording")
		}
		if r.Oversized || len(r.Host) > 2048 || r.Port < 1 || r.Port > 65535 || r.Scheme != "http" && r.Scheme != "https" {
			gap(r.ID, "metadata_unavailable")
			continue
		}
		u := &url.URL{Scheme: r.Scheme, Host: net.JoinHostPort(r.Host, strconv.Itoa(r.Port))}
		parsed, err := url.Parse(u.String())
		if err != nil || parsed.User != nil || parsed.Hostname() != r.Host || parsed.Opaque != "" {
			gap(r.ID, "metadata_unavailable")
			continue
		}
		origins[r.ID] = u
	}
	ops, seenExchanges, sequences := map[string]int{}, map[string]bool{}, map[string]bool{}
	for _, e := range metadata.Exchanges {
		rIndex, exists := recordings[e.RecordingID]
		if !exists || !canonicalID(e.ID) || seenExchanges[e.ID] || e.Sequence < 0 || e.Status < 0 || e.Status > 999 {
			return nil, contract.ErrInvalid
		}
		seenExchanges[e.ID] = true
		seqKey := e.RecordingID + "/" + strconv.Itoa(e.Sequence)
		if sequences[seqKey] {
			return nil, contract.ErrInvalid
		}
		sequences[seqKey] = true
		origin := origins[e.RecordingID]
		if e.Oversized || origin == nil || !reconMethod(e.Method) || len(e.Path) > 8192 || !strings.HasPrefix(e.Path, "/") || strings.Count(e.Path, "/") > 64 {
			gap(e.RecordingID, "metadata_unavailable")
			continue
		}
		// Captured paths are escaped wire representations, while URL.Path is decoded.
		decodedPath, err := url.PathUnescape(e.Path)
		if err != nil {
			gap(e.RecordingID, "metadata_unavailable")
			continue
		}
		key := origin.String() + "\n" + e.Method + "\n" + endpoint.NormalizePath(e.Path)
		opIndex, exists := ops[key]
		if !exists {
			if len(m.Operations) == 64 {
				gap("", "inventory_limit")
				continue
			}
			opIndex = len(m.Operations)
			ops[key] = opIndex
			// Random opaque identity avoids exposing a dictionary-checkable hash
			// of a private literal route. The persisted manifest supplies stability.
			ref := uuid.NewString()
			m.Operations = append(m.Operations, recon.Operation{ID: ref, Origin: origin.String(), Method: e.Method, Path: reconDisplayPath(e.Path), ExchangeRefs: []string{}})
		}
		u := *origin
		u.Path, u.RawPath = decodedPath, e.Path
		inScope := scope.AuthorizeRequest(&http.Request{URL: &u, Method: e.Method, Header: http.Header{}}, nil) == nil
		if !inScope {
			gap(e.RecordingID, "outside_scope")
		}
		op := &m.Operations[opIndex]
		op.ExchangeRefs = append(op.ExchangeRefs, e.ID)
		m.Exchanges = append(m.Exchanges, recon.Exchange{ID: e.ID, RecordingID: e.RecordingID, OperationID: op.ID, Sequence: e.Sequence, Status: e.Status, InScope: inScope})
		m.Recordings[rIndex].SelectedCount++
	}
	for i := range m.Recordings {
		r := &m.Recordings[i]
		r.Complete = r.EntryCount == r.SelectedCount
		if !r.Complete {
			gap(r.ID, "incomplete_recording")
		}
	}
	for i := range m.Operations {
		op := &m.Operations[i]
		for _, e := range m.Exchanges {
			r := m.Recordings[recordings[e.RecordingID]]
			if e.OperationID == op.ID && e.InScope && (r.Kind == "independent" || r.Kind == "scenario" && r.Complete) {
				op.Usable = true
			}
		}
	}
	if metadata.Truncated {
		gap("", "inventory_limit")
	}
	for value := range gaps {
		m.Gaps = append(m.Gaps, value)
	}
	sort.Slice(m.Gaps, func(i, j int) bool {
		if m.Gaps[i].RecordingID == m.Gaps[j].RecordingID {
			return m.Gaps[i].Code < m.Gaps[j].Code
		}
		return m.Gaps[i].RecordingID < m.Gaps[j].RecordingID
	})
	raw, _ := json.Marshal(m)
	return recon.ParseManifest(raw)
}

func reconMethod(value string) bool {
	if len(value) == 0 || len(value) > 32 {
		return false
	}
	for _, c := range value {
		if c < 'A' || c > 'Z' {
			return false
		}
	}
	return true
}

func reconDisplayPath(value string) string {
	segments := strings.FieldsFunc(value, func(c rune) bool { return c == '/' })
	if len(segments) == 0 {
		return "/"
	}
	return strings.Repeat("/[segment]", len(segments))
}
