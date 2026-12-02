package recon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
	"time"

	"github.com/v0lka/sp4rk/tools"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
)

type SnapshotReader interface {
	GetSnapshot(context.Context, string, string) (*contract.Snapshot, error)
}

type Host struct{ reader SnapshotReader }

func New(reader SnapshotReader) (*Host, error) {
	if reader == nil {
		return nil, contract.ErrInvalid
	}
	return &Host{reader: reader}, nil
}

func (h *Host) manifest(ctx context.Context, taskID, snapshotID string) (*Manifest, error) {
	snapshot, err := h.reader.GetSnapshot(ctx, taskID, snapshotID)
	if err != nil {
		return nil, err
	}
	if snapshot == nil || snapshot.ID != snapshotID || snapshot.TaskID != taskID || snapshot.Kind != "input" || !snapshot.Available || !snapshot.ExpiresAt.After(time.Now()) {
		return nil, contract.ErrPermission
	}
	digest := sha256.Sum256(snapshot.Content)
	if hex.EncodeToString(digest[:]) != snapshot.SHA256 {
		return nil, contract.ErrConflict
	}
	manifest, err := ParseManifest(snapshot.Content)
	if err != nil || manifest.TaskID != taskID {
		return nil, contract.ErrPermission
	}
	return manifest, nil
}

func (h *Host) manifests(ctx context.Context, taskID string, input roles.RoleInput) ([]*Manifest, error) {
	if !id(taskID) || len(input.Sources) == 0 || len(input.Sources) > 64 {
		return nil, contract.ErrInvalid
	}
	result := []*Manifest{}
	seen := map[roles.Source]bool{}
	exchanges, operations := 0, 0
	for _, source := range input.Sources {
		if !id(source.ID) || seen[source] || source.Kind != "snapshot" && source.Kind != "step_result" {
			return nil, contract.ErrInvalid
		}
		seen[source] = true
		if source.Kind == "step_result" {
			// The factory authenticates retained dependency results. They never
			// grant access to a recording or replace the selected input manifest.
			continue
		}
		manifest, err := h.manifest(ctx, taskID, source.ID)
		if err != nil {
			return nil, err
		}
		exchanges += len(manifest.Exchanges)
		operations += len(manifest.Operations)
		if exchanges > contract.MaxReconExchanges || operations > 64 {
			return nil, contract.ErrLimit
		}
		result = append(result, manifest)
	}
	if len(result) == 0 {
		return nil, contract.ErrPermission
	}
	return result, nil
}

// CheckScope refuses to reinterpret already redacted scope facts under another
// policy version. Private paths are deliberately unavailable to this reader;
// a trusted fresh import is required for a different constraints identity.
func (h *Host) CheckScope(ctx context.Context, taskID string, input roles.RoleInput, constraintsRefs ...string) error {
	if len(constraintsRefs) == 0 || len(constraintsRefs) > 2 {
		return contract.ErrInvalid
	}
	manifests, err := h.manifests(ctx, taskID, input)
	if err != nil {
		return err
	}
	for _, ref := range constraintsRefs {
		if !id(ref) {
			return contract.ErrPermission
		}
		for _, manifest := range manifests {
			if manifest.ConstraintsRef != ref {
				return contract.ErrPermission
			}
		}
	}
	return nil
}

// Tools constructs only two scoped readers. Each invocation rechecks immutable
// bytes, availability and membership; it cannot name a recording, path or URL.
func (h *Host) Tools(ctx context.Context, taskID string, input roles.RoleInput) ([]tools.Tool, error) {
	if _, err := h.manifests(ctx, taskID, input); err != nil {
		return nil, err
	}
	allowed := map[string]bool{}
	snapshotIDs := []string{}
	for _, source := range input.Sources {
		if source.Kind == "snapshot" {
			allowed[source.ID] = true
			snapshotIDs = append(snapshotIDs, source.ID)
		}
	}
	sort.Strings(snapshotIDs)
	schema, err := readerSchema(snapshotIDs)
	if err != nil {
		return nil, contract.ErrInvalid
	}
	result := make([]tools.Tool, 0, 2)
	for _, name := range []string{"inspect_inputs", "get_endpoint_tree"} {
		description := "Read saved exchanges and recording coverage from an authorized immutable snapshot."
		if name == "get_endpoint_tree" {
			description = "Read saved operations and their exchange references from an authorized immutable snapshot."
		}
		description += " Start each snapshot at offset 0 with limit 16; omitted offset and limit default to 0 and 16. Follow next_offset until it is null. Explicit limits must be integers from 1 through 16. There is no view argument. Paths are redacted and counts cover only this inventory."
		soleSnapshot := ""
		if len(snapshotIDs) == 1 {
			soleSnapshot = snapshotIDs[0]
			description += " The sole immutable input snapshot is already bound by the host. Accepted arguments are only offset and limit; {} reads the first page. Do not supply snapshot_id or another source identifier."
		} else {
			description += " Multiple immutable snapshots are bound. Accepted arguments are snapshot_id, offset and limit; snapshot_id is required and must be copied exactly from the schema enum."
		}
		result = append(result, &readTool{BaseTool: tools.BaseTool{ToolName: name, ToolDescription: description, ToolGroup: tools.GroupRemoteRead, Policy: tools.PolicyAlwaysAllow, Schema: append(json.RawMessage(nil), schema...)}, host: h, taskID: taskID, allowed: allowed, soleSnapshot: soleSnapshot})
	}
	return result, nil
}

func readerSchema(snapshotIDs []string) (json.RawMessage, error) {
	if len(snapshotIDs) == 0 {
		return nil, contract.ErrInvalid
	}
	limits := make([]int, 16)
	for index := range limits {
		limits[index] = index + 1
	}
	required := []string{}
	properties := map[string]any{
		"offset": map[string]any{"type": "integer", "minimum": 0, "maximum": 512, "default": 0, "description": "Optional; defaults to 0 for the first page. Then copy the returned next_offset. A null next_offset ends this snapshot's pages."},
		"limit":  map[string]any{"type": "integer", "minimum": 1, "maximum": 16, "enum": limits, "default": 16, "description": "Optional page size from 1 through 16. Use 16 by default for the first page; never request 100."},
	}
	if len(snapshotIDs) != 1 {
		required = append(required, "snapshot_id")
		properties["snapshot_id"] = map[string]any{"type": "string", "format": "uuid", "enum": snapshotIDs, "description": "Copy one exact authorized snapshot UUID from this enum. A recording, operation, exchange, task, constraint or step-result UUID is not a snapshot UUID."}
	}
	return json.Marshal(map[string]any{
		"type": "object", "additionalProperties": false,
		"properties": properties,
		"required":   required,
	})
}

type pageRequest struct {
	SnapshotID string `json:"snapshot_id"`
	Offset     int    `json:"offset"`
	Limit      int    `json:"limit"`
}

type readTool struct {
	tools.BaseTool
	host         *Host
	taskID       string
	allowed      map[string]bool
	soleSnapshot string
}

func (t *readTool) Execute(ctx context.Context, raw json.RawMessage) (tools.ToolResult, error) {
	if err := ctx.Err(); err != nil {
		return tools.ToolResult{}, err
	}
	request := struct {
		SnapshotID string `json:"snapshot_id,omitempty"`
		Offset     int    `json:"offset,omitempty"`
		Limit      int    `json:"limit,omitempty"`
	}{SnapshotID: t.soleSnapshot, Limit: 16}
	if strictJSON(raw, 2048, &request) != nil || !id(request.SnapshotID) || request.Offset < 0 || request.Offset > contract.MaxReconExchanges || request.Limit < 1 || request.Limit > 16 {
		return tools.ToolResult{}, contract.ErrInvalid
	}
	if !t.allowed[request.SnapshotID] {
		return tools.ToolResult{}, contract.ErrPermission
	}
	m, err := t.host.manifest(ctx, t.taskID, request.SnapshotID)
	if err != nil {
		return tools.ToolResult{}, err
	}
	var result any
	if t.Name() == "inspect_inputs" {
		start, end := min(request.Offset, len(m.Exchanges)), min(request.Offset+request.Limit, len(m.Exchanges))
		rStart, rEnd := min(request.Offset, len(m.Recordings)), min(request.Offset+request.Limit, len(m.Recordings))
		gStart, gEnd := min(request.Offset, len(m.Gaps)), min(request.Offset+request.Limit, len(m.Gaps))
		total := max(len(m.Exchanges), len(m.Recordings), len(m.Gaps))
		result = struct {
			SnapshotID      string      `json:"snapshot_id"`
			Recordings      []Recording `json:"recordings"`
			Gaps            []Gap       `json:"gaps"`
			Items           []Exchange  `json:"items"`
			Total           int         `json:"total"`
			RecordingsTotal int         `json:"recordings_total"`
			GapsTotal       int         `json:"gaps_total"`
			NextOffset      *int        `json:"next_offset"`
			Redacted        bool        `json:"redacted"`
		}{request.SnapshotID, m.Recordings[rStart:rEnd], m.Gaps[gStart:gEnd], m.Exchanges[start:end], len(m.Exchanges), len(m.Recordings), len(m.Gaps), nextOffset(min(request.Offset+request.Limit, total), total), true}
	} else {
		start, end := min(request.Offset, len(m.Operations)), min(request.Offset+request.Limit, len(m.Operations))
		for {
			result = struct {
				SnapshotID string      `json:"snapshot_id"`
				Items      []Operation `json:"items"`
				Total      int         `json:"total"`
				NextOffset *int        `json:"next_offset"`
				Redacted   bool        `json:"redacted"`
			}{request.SnapshotID, m.Operations[start:end], len(m.Operations), nextOffset(end, len(m.Operations)), true}
			content, err := json.Marshal(result)
			if err == nil && len(content) <= 32<<10 {
				return tools.ToolResult{Content: string(content)}, nil
			}
			if end-start <= 1 {
				return tools.ToolResult{}, contract.ErrLimit
			}
			// Byte bounds may reduce a requested page; NextOffset always names
			// the first omitted operation, so no inventory fact is skipped.
			end--
		}
	}
	content, err := json.Marshal(result)
	if err != nil || len(content) > 32<<10 {
		return tools.ToolResult{}, contract.ErrLimit
	}
	return tools.ToolResult{Content: string(content)}, nil
}

func nextOffset(end, total int) *int {
	if end == total {
		return nil
	}
	return &end
}

// ValidateResult checks references and sequence facts against the original
// selected inventory. Recorded sequence order is evidence of order, not proof
// of an authentication or application data dependency.
func (h *Host) ValidateResult(ctx context.Context, taskID string, input roles.RoleInput, result *contract.RoleResult) error {
	if roles.ValidateResult("recon", result) != nil {
		return contract.ErrRoleResult
	}
	manifests, err := h.manifests(ctx, taskID, input)
	if err != nil {
		return err
	}
	parsed, _ := roles.DecodeData("recon", result.Data)
	data := parsed.(*roles.ReconData)
	operations, exchanges, recordings := map[string]Operation{}, map[string]Exchange{}, map[string]Recording{}
	hasGaps := false
	for _, manifest := range manifests {
		hasGaps = hasGaps || len(manifest.Gaps) != 0
		for _, r := range manifest.Recordings {
			if _, exists := recordings[r.ID]; exists {
				// Different inventories may capture different versions or ordering
				// of one mutable recording; they cannot prove a common scenario.
				return contract.ErrConflict
			}
			hasGaps = hasGaps || !r.Complete || r.Kind == "unclassified"
			recordings[r.ID] = r
		}
		for _, o := range manifest.Operations {
			if _, exists := operations[o.ID]; exists {
				return contract.ErrConflict
			}
			operations[o.ID] = o
		}
		for _, e := range manifest.Exchanges {
			if _, exists := exchanges[e.ID]; exists {
				return contract.ErrConflict
			}
			exchanges[e.ID] = e
		}
	}
	selectedOperations, selectedExchanges := map[string]bool{}, map[string]bool{}
	for _, ref := range data.OperationRefs {
		if _, exists := operations[ref]; !exists {
			return contract.ErrRoleResult
		}
		selectedOperations[ref] = true
	}
	for _, ref := range data.ExchangeRefs {
		e, exists := exchanges[ref]
		if !exists || !selectedOperations[e.OperationID] {
			return contract.ErrRoleResult
		}
		selectedExchanges[ref] = true
	}
	for _, ref := range data.Coverage.UsableOperationRefs {
		o, exists := operations[ref]
		if !exists || !selectedOperations[ref] || !o.Usable {
			return contract.ErrRoleResult
		}
		observed := false
		for _, e := range o.ExchangeRefs {
			observed = observed || selectedExchanges[e] && exchanges[e].InScope
		}
		if !observed {
			return contract.ErrRoleResult
		}
	}
	if hasGaps && len(data.Coverage.MissingInputs) == 0 || result.Outcome == "ready" && (hasGaps || len(data.Coverage.UsableOperationRefs) == 0 || len(data.Coverage.MissingInputs) != 0) {
		return contract.ErrRoleResult
	}
	var order selectedOrder
	if len(data.SetupDependencies) != 0 {
		order = indexSelectedOrder(exchanges, recordings, selectedExchanges)
	}
	edges := map[string][]string{}
	for _, dependency := range data.SetupDependencies {
		if !selectedOperations[dependency.OperationRef] {
			return contract.ErrRoleResult
		}
		if _, exists := edges[dependency.OperationRef]; exists {
			return contract.ErrRoleResult
		}
		edges[dependency.OperationRef] = dependency.DependsOn
		for _, parent := range dependency.DependsOn {
			if !selectedOperations[parent] || parent == dependency.OperationRef || !order.precedes(parent, dependency.OperationRef) {
				return contract.ErrRoleResult
			}
		}
	}
	state := map[string]int{}
	var visit func(string) bool
	visit = func(ref string) bool {
		if state[ref] == 1 {
			return false
		}
		if state[ref] == 2 {
			return true
		}
		state[ref] = 1
		for _, parent := range edges[ref] {
			if !visit(parent) {
				return false
			}
		}
		state[ref] = 2
		return true
	}
	for ref := range edges {
		if !visit(ref) {
			return contract.ErrRoleResult
		}
	}
	return nil
}

type sequenceRange struct{ first, last int }

// Operation -> complete scenario -> selected sequence bounds. Only an earlier
// parent and a later child in the same scenario establish recorded order.
type selectedOrder map[string]map[string]sequenceRange

func indexSelectedOrder(exchanges map[string]Exchange, recordings map[string]Recording, selected map[string]bool) selectedOrder {
	order := selectedOrder{}
	for _, e := range exchanges {
		r := recordings[e.RecordingID]
		if !selected[e.ID] || r.Kind != "scenario" || !r.Complete {
			continue
		}
		scenarios := order[e.OperationID]
		if scenarios == nil {
			scenarios = map[string]sequenceRange{}
			order[e.OperationID] = scenarios
		}
		bounds, exists := scenarios[e.RecordingID]
		if !exists {
			bounds = sequenceRange{e.Sequence, e.Sequence}
		} else {
			bounds.first, bounds.last = min(bounds.first, e.Sequence), max(bounds.last, e.Sequence)
		}
		scenarios[e.RecordingID] = bounds
	}
	return order
}

func (order selectedOrder) precedes(parent, child string) bool {
	for recording, a := range order[parent] {
		if b, exists := order[child][recording]; exists && a.first < b.last {
			return true
		}
	}
	return false
}
