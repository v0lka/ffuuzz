package cli

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
	"time"

	"github.com/google/uuid"

	"ffuuzz/internal/autopilot"
	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
	"ffuuzz/internal/autopilotadapter"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
)

type triageEvidenceReader interface {
	CaptureFindingEvidence(context.Context, string, int64) (*operations.FindingEvidenceSource, error)
}

type triageEvidenceRun struct {
	SourceRef          string `json:"source_ref"`
	CampaignRef        string `json:"campaign_ref"`
	RunRef             string `json:"run_ref"`
	PendingObservation bool   `json:"pending_observation"`
}

// Only explicitly selected, redacted facts are retained here. Raw findings,
// artifact paths and captured HTTP bytes never enter this snapshot or tools.
type triageEvidenceBundle struct {
	SchemaVersion  int                               `json:"schema_version"`
	TaskID         string                            `json:"task_id"`
	StepID         string                            `json:"step_id"`
	PlanVersion    int64                             `json:"plan_version"`
	ConstraintsRef string                            `json:"constraints_ref"`
	Sources        []triageEvidenceRun               `json:"sources"`
	Input          autopilot.TriageInputInfo         `json:"input"`
	Findings       []autopilot.TriageFindingDetail   `json:"findings"`
	Evidence       []autopilot.TriageFindingEvidence `json:"evidence"`
}

func selectedTriageRuns(doc contract.Document, binding autopilot.RoleBinding) ([]triageEvidenceRun, error) {
	if binding.TaskID != doc.Task.ID || binding.RoleID != "triage" || !canonicalReconID(binding.StepID) || binding.PlanVersion < 1 || roles.ValidateInput("triage", &binding.Input) != nil || binding.Input.TaskID != binding.TaskID || binding.Input.StepID != binding.StepID || binding.Input.PlanVersion != binding.PlanVersion {
		return nil, contract.ErrPermission
	}
	runs := []triageEvidenceRun{}
	seen := map[string]bool{}
	for _, source := range binding.Input.Input.Sources {
		d, exists := doc.Delegations[source.ID]
		if source.Kind != "step_result" || !exists || d.ID != source.ID || d.Status != "completed" || d.Execution == nil || d.Execution.RoleID != "fuzzer" || d.Result == nil || doc.Steps[d.StepID].Role != "fuzzer" || d.PlanVersion > binding.PlanVersion {
			return nil, contract.ErrPermission
		}
		input, err := roles.ParseInput("fuzzer", d.Execution.Input)
		if err != nil || input.TaskID != binding.TaskID || input.StepID != d.StepID || input.PlanVersion != d.PlanVersion || fuzzerSHA(d.Execution.Input) != d.Execution.InputSHA256 {
			return nil, contract.ErrPermission
		}
		decoded, err := roles.DecodeData("fuzzer", d.Result.Data)
		if err != nil {
			return nil, contract.ErrPermission
		}
		data := decoded.(*roles.FuzzerData)
		state := doc.FuzzerSteps[d.StepID]
		if state.StepID != d.StepID || !canonicalReconID(state.RunID) || !canonicalReconID(state.CampaignID) || !canonicalReconID(state.StartOperationID) || len(data.RunRefs) != 1 || len(data.CampaignRefs) != 1 || data.RunRefs[0] != state.RunID || data.CampaignRefs[0] != state.CampaignID || seen[state.RunID] {
			return nil, contract.ErrPermission
		}
		owned := false
		for _, resource := range doc.Resources {
			action := doc.Actions[resource.ActionID]
			if resource.Kind != "run" || resource.ResourceID != state.CampaignID || resource.RunID != state.RunID || action.StepID != d.StepID || action.Kind != "campaign_start" || action.ID != resource.ActionID {
				continue
			}
			for _, preparation := range doc.Resources {
				if preparation.ActionID == action.ID && preparation.Kind == "operation" && preparation.ResourceID == state.StartOperationID {
					owned = true
				}
			}
		}
		if !owned {
			return nil, contract.ErrPermission
		}
		seen[state.RunID] = true
		runs = append(runs, triageEvidenceRun{SourceRef: source.ID, CampaignRef: state.CampaignID, RunRef: state.RunID, PendingObservation: state.ObservationPending || data.PendingObservation})
	}
	sort.Slice(runs, func(i, j int) bool { return runs[i].SourceRef < runs[j].SourceRef })
	return runs, nil
}

func triageBundleID(binding autopilot.RoleBinding, sources []triageEvidenceRun) string {
	// Pending observation may settle later; it is a captured fact and never
	// changes the stable snapshot identity of this selected source result.
	ids := []string{binding.TaskID, binding.StepID, binding.Input.ConstraintsRef}
	for _, source := range sources {
		ids = append(ids, source.SourceRef, source.CampaignRef, source.RunRef)
	}
	raw, _ := json.Marshal(struct {
		Version int64
		IDs     []string
	}{binding.PlanVersion, ids})
	return uuid.NewSHA1(uuid.NameSpaceOID, raw).String()
}

func triageProjectionPorts(service *autopilot.TaskService, findings contract.RunFindingReader, reader triageEvidenceReader) (autopilot.TriagePorts, error) {
	if service == nil || findings == nil || reader == nil {
		return autopilot.TriagePorts{}, contract.ErrInvalid
	}
	read := func(ctx context.Context, binding autopilot.RoleBinding, sources []triageEvidenceRun) (*triageEvidenceBundle, *contract.Snapshot, error) {
		id := triageBundleID(binding, sources)
		snapshot, err := service.GetSnapshot(ctx, binding.TaskID, id)
		if err != nil {
			return nil, nil, err
		}
		if snapshot.Kind != "triage_evidence" || !snapshot.Available || !snapshot.ExpiresAt.After(time.Now()) {
			return nil, nil, contract.ErrExecutionInputsUnavailable
		}
		var bundle triageEvidenceBundle
		if json.Unmarshal(snapshot.Content, &bundle) != nil || bundle.SchemaVersion != 1 || bundle.TaskID != binding.TaskID || bundle.StepID != binding.StepID || bundle.PlanVersion != binding.PlanVersion || bundle.ConstraintsRef != binding.Input.ConstraintsRef || !sameTriageSourceIdentity(bundle.Sources, sources) {
			return nil, nil, contract.ErrConflict
		}
		return &bundle, snapshot, nil
	}
	load := func(ctx context.Context, binding autopilot.RoleBinding) (*triageEvidenceBundle, error) {
		view, err := service.Get(ctx, binding.TaskID)
		if err != nil {
			return nil, err
		}
		sources, err := selectedTriageRuns(view.Document, binding)
		if err != nil {
			return nil, err
		}
		id := triageBundleID(binding, sources)
		if bundle, _, err := read(ctx, binding, sources); !errors.Is(err, contract.ErrNotFound) {
			return bundle, err
		}
		bundle, err := captureTriageEvidence(ctx, binding, sources, id, findings, reader)
		if err != nil {
			return nil, err
		}
		content, err := json.Marshal(bundle)
		if err != nil || len(content) > contract.MaxSnapshotBytes {
			return nil, contract.ErrLimit
		}
		expiry := view.Document.Task.StartedAt.Add(24 * time.Hour)
		if view.Document.Task.StartedAt.IsZero() {
			return nil, contract.ErrPermission
		}
		if err := service.PutSnapshot(ctx, contract.Snapshot{ID: id, TaskID: binding.TaskID, Kind: "triage_evidence", Content: content, ExpiresAt: expiry}); err != nil && !errors.Is(err, contract.ErrConflict) {
			return nil, err
		}
		// A concurrent capture can win publication. Always observe that first
		// immutable source, never return a second uncommitted projection.
		published, _, err := read(ctx, binding, sources)
		return published, err
	}
	return autopilot.TriagePorts{
		Input: func(ctx context.Context, binding autopilot.RoleBinding) (autopilot.TriageInputInfo, error) {
			bundle, err := load(ctx, binding)
			if err != nil {
				return autopilot.TriageInputInfo{}, err
			}
			return bundle.Input, nil
		},
		Detail: func(ctx context.Context, binding autopilot.RoleBinding, findingID string) (autopilot.TriageFindingDetail, error) {
			bundle, err := load(ctx, binding)
			if err != nil {
				return autopilot.TriageFindingDetail{}, err
			}
			for _, finding := range bundle.Findings {
				if finding.FindingRef == findingID {
					return finding, nil
				}
			}
			return autopilot.TriageFindingDetail{}, contract.ErrPermission
		},
		Evidence: func(ctx context.Context, binding autopilot.RoleBinding, findingID string) (autopilot.TriageFindingEvidence, error) {
			bundle, err := load(ctx, binding)
			if err != nil {
				return autopilot.TriageFindingEvidence{}, err
			}
			for _, evidence := range bundle.Evidence {
				if evidence.FindingRef == findingID {
					return evidence, nil
				}
			}
			return autopilot.TriageFindingEvidence{}, contract.ErrPermission
		},
		Source: func(ctx context.Context, binding autopilot.RoleBinding, findingID, runID string) (contract.AttemptSource, error) {
			view, err := service.Get(ctx, binding.TaskID)
			if err != nil {
				return contract.AttemptSource{}, err
			}
			sources, err := selectedTriageRuns(view.Document, binding)
			if err != nil {
				return contract.AttemptSource{}, err
			}
			// Admission consumes the first published evidence only. A missing or
			// expired snapshot is never replaced by a fresh capture here.
			bundle, snapshot, err := read(ctx, binding, sources)
			if errors.Is(err, contract.ErrNotFound) {
				err = contract.ErrExecutionInputsUnavailable
			}
			if err != nil {
				return contract.AttemptSource{}, err
			}
			return triageAttemptSource(bundle, snapshot, findingID, runID)
		},
	}, nil
}

func triageAttemptSource(bundle *triageEvidenceBundle, snapshot *contract.Snapshot, findingID, runID string) (contract.AttemptSource, error) {
	if !canonicalReconID(findingID) || !canonicalReconID(runID) {
		return contract.AttemptSource{}, contract.ErrPermission
	}
	member := func(refs []string, id string) bool {
		for _, ref := range refs {
			if ref == id {
				return true
			}
		}
		return false
	}
	if !member(bundle.Input.FindingRefs, findingID) || !member(bundle.Input.RunRefs, runID) {
		return contract.AttemptSource{}, contract.ErrPermission
	}
	campaign := ""
	for _, selected := range bundle.Sources {
		if selected.RunRef == runID {
			if campaign != "" || !canonicalReconID(selected.CampaignRef) {
				return contract.AttemptSource{}, contract.ErrPermission
			}
			campaign = selected.CampaignRef
		}
	}
	var proof *autopilot.TriageFindingEvidence
	for i := range bundle.Evidence {
		candidate := &bundle.Evidence[i]
		if candidate.FindingRef == findingID {
			if proof != nil {
				return contract.AttemptSource{}, contract.ErrPermission
			}
			proof = candidate
		}
	}
	if campaign == "" || proof == nil || !member(proof.RunRefs, runID) {
		return contract.AttemptSource{}, contract.ErrPermission
	}
	if proof.State != "ready" || proof.ArtifactState != "READY" || proof.ArtifactSizeBytes == 0 || proof.ArtifactRunRef == "" {
		return contract.AttemptSource{}, contract.ErrExecutionInputsUnavailable
	}
	digest, err := hex.DecodeString(proof.ArtifactSHA256)
	if !canonicalReconID(proof.EvidenceRef) || !canonicalReconID(proof.ArtifactRef) || !canonicalReconID(proof.ArtifactRunRef) || proof.ArtifactSizeBytes < 0 || proof.ArtifactSizeBytes > contract.MaxAttemptArtifactBytes || err != nil || len(digest) != 32 || hex.EncodeToString(digest) != proof.ArtifactSHA256 {
		return contract.AttemptSource{}, contract.ErrPermission
	}
	return contract.AttemptSource{SnapshotID: snapshot.ID, SnapshotSHA256: snapshot.SHA256, EvidenceID: proof.EvidenceRef, FindingID: findingID, CampaignID: campaign, OccurrenceRunID: runID, ArtifactID: proof.ArtifactRef, ArtifactRunID: proof.ArtifactRunRef, ArtifactSHA256: proof.ArtifactSHA256, ArtifactSizeBytes: proof.ArtifactSizeBytes}, nil
}

func sameTriageSourceIdentity(a, b []triageEvidenceRun) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		left, right := a[i], b[i]
		left.PendingObservation, right.PendingObservation = false, false
		if left != right {
			return false
		}
	}
	return true
}

func captureTriageEvidence(ctx context.Context, binding autopilot.RoleBinding, sources []triageEvidenceRun, bundleID string, findings contract.RunFindingReader, reader triageEvidenceReader) (*triageEvidenceBundle, error) {
	bundle := &triageEvidenceBundle{SchemaVersion: 1, TaskID: binding.TaskID, StepID: binding.StepID, PlanVersion: binding.PlanVersion, ConstraintsRef: binding.Input.ConstraintsRef, Sources: sources, Input: autopilot.TriageInputInfo{FindingRefs: []string{}, RunRefs: []string{}}, Findings: []autopilot.TriageFindingDetail{}, Evidence: []autopilot.TriageFindingEvidence{}}
	memberships, campaigns := map[string][]string{}, map[string]string{}
	for _, source := range sources {
		bundle.Input.RunRefs = append(bundle.Input.RunRefs, source.RunRef)
		bundle.Input.Truncated = bundle.Input.Truncated || source.PendingObservation
		refs, err := findings.RunFindingRefs(ctx, source.CampaignRef, source.RunRef, 65, 0)
		if err != nil {
			return nil, err
		}
		if len(refs) > 64 {
			bundle.Input.Truncated = true
			refs = refs[:64]
		}
		seen := map[string]bool{}
		for _, id := range refs {
			if !canonicalReconID(id) || seen[id] || campaigns[id] != "" && campaigns[id] != source.CampaignRef {
				return nil, contract.ErrConflict
			}
			seen[id], campaigns[id] = true, source.CampaignRef
			memberships[id] = append(memberships[id], source.RunRef)
		}
	}
	sort.Strings(bundle.Input.RunRefs)
	for id := range memberships {
		bundle.Input.FindingRefs = append(bundle.Input.FindingRefs, id)
	}
	sort.Strings(bundle.Input.FindingRefs)
	if len(bundle.Input.FindingRefs) > 64 {
		bundle.Input.Truncated = true
		bundle.Input.FindingRefs = bundle.Input.FindingRefs[:64]
	}
	for _, id := range bundle.Input.FindingRefs {
		sort.Strings(memberships[id])
		source, err := reader.CaptureFindingEvidence(ctx, id, 4<<20)
		if operations.PublicError(err).Code == "NOT_FOUND" {
			source, err = &operations.FindingEvidenceSource{Finding: model.Finding{ID: id, CampaignID: campaigns[id]}, State: "unavailable"}, nil
		}
		if err != nil {
			return nil, fuzzerApplicationError(err)
		}
		if source == nil || source.Finding.ID != id || source.Finding.CampaignID != campaigns[id] {
			return nil, contract.ErrConflict
		}
		detail, evidence := autopilotadapter.ProjectFindingEvidence(source, memberships[id], bundleID)
		bundle.Findings = append(bundle.Findings, detail)
		bundle.Evidence = append(bundle.Evidence, evidence)
	}
	return bundle, nil
}

func autopilotTriagePorts(service *autopilot.TaskService, ops *operations.Service, findings contract.RunFindingReader) (autopilot.RolePorts, error) {
	if ops == nil || ops.FindingService == nil {
		return autopilot.RolePorts{}, contract.ErrInvalid
	}
	ports, err := triageProjectionPorts(service, findings, ops)
	if err != nil {
		return autopilot.RolePorts{}, err
	}
	preparer, err := newAttemptArtifactPreparer(service, ops.FindingService)
	if err != nil {
		return autopilot.RolePorts{}, err
	}
	executor, err := newPreparedAttemptExecutor(service, ops.FindingService)
	if err != nil {
		return autopilot.RolePorts{}, err
	}
	attempts, err := autopilotAttemptHost(service, preparer, executor)
	if err != nil {
		return autopilot.RolePorts{}, err
	}
	host, err := autopilot.NewActiveTriageHost(service, ports, attempts)
	if err != nil {
		return autopilot.RolePorts{}, err
	}
	return autopilot.RolePorts{Prepare: host.Prepare, Tools: host.Tools, ValidateResult: host.ValidateResult, Cleanup: host.Cleanup}, nil
}
