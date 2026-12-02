package autopilot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"time"

	"github.com/google/uuid"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
)

// These trusted application commands maintain metadata only. They are not
// advertised to a role and do not enqueue work in the legacy replay worker.
type ReserveAttemptRequest struct {
	Command
	DelegationID string
	Source       contract.AttemptSource
	Runs         int
}

func (s *TaskService) ReserveReproductionAttempt(ctx context.Context, req ReserveAttemptRequest) (*contract.ReproductionAttempt, error) {
	if s.attempts == nil {
		return nil, public(contract.ErrRoleUnavailable)
	}
	var record contract.ReproductionAttempt
	r, err := s.mutateWithSave(ctx, req.Command, "reproduction_reserved", struct {
		Delegation string
		Source     contract.AttemptSource
		Runs       int
	}{req.DelegationID, req.Source, req.Runs}, false, func(doc *contract.Document) (string, error) {
		if doc.Task.State != contract.Running || !doc.Task.DeadlineAt.After(time.Now()) || req.Runs < 3 || req.Runs > 20 || !validID(req.DelegationID) {
			return "", contract.ErrInvalid
		}
		if hasUnknownWork(doc) || len(doc.Actions) >= contract.MaxActions || len(doc.Resources) >= contract.MaxResources {
			return "", contract.ErrConflict
		}
		delegation, ok := doc.Delegations[req.DelegationID]
		if !ok || delegation.ID != req.DelegationID || delegation.Status != "running" || delegation.Epoch != s.epoch || delegation.Execution == nil || delegation.Execution.RoleID != "triage" || doc.Task.PlanVersion != delegation.PlanVersion || doc.Steps[delegation.StepID].Role != "triage" || doc.Steps[delegation.StepID].Status != "running" {
			return "", contract.ErrPermission
		}
		if err := s.validateAttemptSource(ctx, doc, delegation, req.Source); err != nil {
			return "", err
		}
		now := attemptTime()
		actionID, resourceID, attemptID, requestKey := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
		record = contract.ReproductionAttempt{ID: attemptID, Owner: contract.AttemptOwner{TaskID: doc.Task.ID, PlanVersion: delegation.PlanVersion, StepID: delegation.StepID, DelegationID: delegation.ID, ActionID: actionID, RequestKey: requestKey}, Source: req.Source, Runs: req.Runs, Epoch: s.epoch, State: contract.AttemptReserved, Result: contract.AttemptResult{Verdict: "unknown", Runs: req.Runs}, CreatedAt: now}
		doc.Actions[actionID] = contract.Action{ID: actionID, StepID: delegation.StepID, Kind: "reproduce", RequestKey: requestKey, Status: "accepted"}
		doc.Resources[resourceID] = contract.Resource{ID: resourceID, ActionID: actionID, Kind: "reproduction", ResourceID: attemptID, RunID: req.Source.OccurrenceRunID, Status: "reserved"}
		return attemptID, nil
	}, func(ctx context.Context, w contract.Write) (contract.Receipt, error) {
		return s.attempts.SaveAttempt(ctx, contract.AttemptWrite{Write: w, Attempt: record, Create: true})
	})
	if err != nil {
		return nil, err
	}
	return s.GetReproductionAttempt(ctx, req.TaskID, r.EntityID)
}

type attemptBundle struct {
	SchemaVersion  int    `json:"schema_version"`
	TaskID         string `json:"task_id"`
	StepID         string `json:"step_id"`
	PlanVersion    int64  `json:"plan_version"`
	ConstraintsRef string `json:"constraints_ref"`
	Sources        []struct {
		SourceRef          string `json:"source_ref"`
		CampaignRef        string `json:"campaign_ref"`
		RunRef             string `json:"run_ref"`
		PendingObservation bool   `json:"pending_observation"`
	} `json:"sources"`
	Input    TriageInputInfo         `json:"input"`
	Evidence []TriageFindingEvidence `json:"evidence"`
}

func (s *TaskService) validateAttemptSource(ctx context.Context, doc *contract.Document, delegation contract.Delegation, source contract.AttemptSource) error {
	if source.ArtifactRunID == "" || source.ArtifactSizeBytes == 0 {
		return contract.ErrExecutionInputsUnavailable
	}
	if !validAttemptSource(source) {
		return contract.ErrInvalid
	}
	input, err := roles.ParseInput("triage", delegation.Execution.Input)
	sum := sha256.Sum256(delegation.Execution.Input)
	if err != nil || hex.EncodeToString(sum[:]) != delegation.Execution.InputSHA256 || input.TaskID != doc.Task.ID || input.StepID != delegation.StepID || input.PlanVersion != delegation.PlanVersion {
		return contract.ErrPermission
	}
	snapshot, err := s.requireSnapshot(ctx, doc.Task.ID, source.SnapshotID, "triage_evidence")
	if err != nil {
		return err
	}
	var bundle attemptBundle
	if snapshot.SHA256 != source.SnapshotSHA256 || json.Unmarshal(snapshot.Content, &bundle) != nil || bundle.SchemaVersion != 1 || bundle.TaskID != doc.Task.ID || bundle.StepID != delegation.StepID || bundle.PlanVersion != delegation.PlanVersion || bundle.ConstraintsRef != input.ConstraintsRef || !triageInfo(bundle.Input) || !triageMember(bundle.Input.FindingRefs, source.FindingID) || !triageMember(bundle.Input.RunRefs, source.OccurrenceRunID) {
		return contract.ErrPermission
	}
	matchedSource := false
	for _, selected := range bundle.Sources {
		if selected.CampaignRef != source.CampaignID || selected.RunRef != source.OccurrenceRunID {
			continue
		}
		accepted := false
		for _, selectedInput := range input.Input.Sources {
			accepted = accepted || selectedInput.Kind == "step_result" && selectedInput.ID == selected.SourceRef
		}
		fuzzer, exists := doc.Delegations[selected.SourceRef]
		if !accepted || !exists || fuzzer.Status != "completed" || fuzzer.Execution == nil || fuzzer.Execution.RoleID != "fuzzer" || fuzzer.Result == nil || fuzzer.PlanVersion > delegation.PlanVersion || doc.Steps[fuzzer.StepID].Role != "fuzzer" {
			return contract.ErrPermission
		}
		decoded, decodeErr := roles.DecodeData("fuzzer", fuzzer.Result.Data)
		state := doc.FuzzerSteps[fuzzer.StepID]
		if decodeErr != nil || state.CampaignID != source.CampaignID || state.RunID != source.OccurrenceRunID {
			return contract.ErrPermission
		}
		data := decoded.(*roles.FuzzerData)
		if !triageMember(data.CampaignRefs, source.CampaignID) || !triageMember(data.RunRefs, source.OccurrenceRunID) {
			return contract.ErrPermission
		}
		matchedSource = true
	}
	matchedEvidence := false
	for _, evidence := range bundle.Evidence {
		if evidence.EvidenceRef != source.EvidenceID || evidence.FindingRef != source.FindingID {
			continue
		}
		if matchedEvidence || evidence.State != "ready" || evidence.ArtifactState != "READY" || !triageMember(evidence.RunRefs, source.OccurrenceRunID) || evidence.ArtifactRef != source.ArtifactID || evidence.ArtifactRunRef != source.ArtifactRunID || evidence.ArtifactSHA256 != source.ArtifactSHA256 || evidence.ArtifactSizeBytes != source.ArtifactSizeBytes {
			return contract.ErrPermission
		}
		matchedEvidence = true
	}
	if !matchedSource || !matchedEvidence {
		return contract.ErrPermission
	}
	return nil
}

func validAttemptSource(source contract.AttemptSource) bool {
	for _, id := range []string{source.SnapshotID, source.EvidenceID, source.FindingID, source.CampaignID, source.OccurrenceRunID, source.ArtifactID, source.ArtifactRunID} {
		if !validID(id) {
			return false
		}
	}
	return source.ArtifactSizeBytes > 0 && source.ArtifactSizeBytes <= contract.MaxAttemptArtifactBytes && digestString(source.SnapshotSHA256) && digestString(source.ArtifactSHA256)
}

// Get/List observe exact historical identities even after Stop or completion.
func (s *TaskService) GetReproductionAttempt(ctx context.Context, taskID, id string) (*contract.ReproductionAttempt, error) {
	if s.attempts == nil {
		return nil, public(contract.ErrRoleUnavailable)
	}
	if !validID(taskID) || !validID(id) {
		return nil, public(contract.ErrInvalid)
	}
	v, err := s.Get(ctx, taskID)
	if err != nil {
		return nil, err
	}
	record, err := s.attempts.GetAttempt(ctx, taskID, id)
	if err != nil {
		return nil, public(err)
	}
	if !attemptOwned(&v.Document, record) {
		return nil, public(contract.ErrPermission)
	}
	return record, nil
}

func (s *TaskService) ListReproductionAttempts(ctx context.Context, taskID string, limit, offset int) ([]contract.ReproductionAttempt, error) {
	if s.attempts == nil {
		return nil, public(contract.ErrRoleUnavailable)
	}
	if !validID(taskID) || limit < 1 || limit > contract.MaxTaskAttempts || offset < 0 || offset > 1000000 {
		return nil, public(contract.ErrInvalid)
	}
	v, err := s.Get(ctx, taskID)
	if err != nil {
		return nil, err
	}
	records, err := s.attempts.ListAttempts(ctx, taskID, limit, offset)
	if err != nil {
		return nil, public(err)
	}
	for i := range records {
		if !attemptOwned(&v.Document, &records[i]) {
			return nil, public(contract.ErrPermission)
		}
	}
	return records, nil
}

func attemptOwned(doc *contract.Document, record *contract.ReproductionAttempt) bool {
	if record == nil || record.Owner.TaskID != doc.Task.ID {
		return false
	}
	owner := record.Owner
	action, ok := doc.Actions[owner.ActionID]
	delegation, exists := doc.Delegations[owner.DelegationID]
	if !ok || !exists || action.ID != owner.ActionID || action.Kind != "reproduce" || action.StepID != owner.StepID || action.RequestKey != owner.RequestKey || delegation.ID != owner.DelegationID || delegation.StepID != owner.StepID || delegation.PlanVersion != owner.PlanVersion || doc.Steps[owner.StepID].Role != "triage" {
		return false
	}
	for _, resource := range doc.Resources {
		if resource.ActionID == owner.ActionID && resource.Kind == "reproduction" && resource.ResourceID == record.ID && resource.RunID == record.Source.OccurrenceRunID {
			return true
		}
	}
	return false
}

type AttemptRequest struct {
	Command
	AttemptID string
}

// ClaimReproductionAttempt reserves worker ownership. Execution and each send
// require separate admission.
func (s *TaskService) ClaimReproductionAttempt(ctx context.Context, req AttemptRequest) (*contract.ReproductionAttempt, error) {
	return s.claimReproductionAttempt(ctx, req, uuid.NewString())
}

func (s *TaskService) claimReproductionAttempt(ctx context.Context, req AttemptRequest, claimID string) (*contract.ReproductionAttempt, error) {
	if err := s.checkAttemptLifecycle(ctx, req.TaskID, req.AttemptID); err != nil {
		return nil, public(err)
	}
	return s.changeAttempt(ctx, req, "reproduction_claimed", req.AttemptID, false, func(doc *contract.Document, record *contract.ReproductionAttempt) error {
		if doc.Task.State != contract.Running || !doc.Task.DeadlineAt.After(time.Now()) || record.State != contract.AttemptReserved || record.CancelRequested || hasUnknownWork(doc) {
			return contract.ErrConflict
		}
		owner := record.Owner
		delegation, exists := doc.Delegations[owner.DelegationID]
		if !exists || doc.Task.PlanVersion != owner.PlanVersion || delegation.ID != owner.DelegationID || delegation.StepID != owner.StepID || delegation.PlanVersion != owner.PlanVersion || delegation.Status != "running" || delegation.Epoch != s.epoch || delegation.Execution == nil || delegation.Execution.RoleID != "triage" || doc.Steps[owner.StepID].Status != "running" {
			return contract.ErrPermission
		}
		record.State, record.ClaimID, record.StartedAt = contract.AttemptRunning, claimID, attemptTime()
		return nil
	})
}

func (s *TaskService) CancelReproductionAttempt(ctx context.Context, req AttemptRequest) (*contract.ReproductionAttempt, error) {
	localIntent := false
	record, err := s.changeAttempt(ctx, req, "reproduction_cancelled", req.AttemptID, true, func(_ *contract.Document, record *contract.ReproductionAttempt) error {
		localIntent = true // ownership and epoch were checked before this callback
		if record.State.Terminal() {
			return nil
		}
		record.CancelRequested = true
		if record.State == contract.AttemptReserved {
			record.State, record.FinishedAt = contract.AttemptCancelled, attemptTime()
			record.Result = contract.AttemptResult{Verdict: "unknown", CompletionReason: "cancelled", Runs: record.Runs}
		}
		return nil
	})
	if localIntent {
		s.requestAttemptTrafficCancel(req.TaskID, req.AttemptID)
	}
	if s.attempts != nil {
		s.syncAttemptTraffic(ctx, req.TaskID, req.AttemptID, record)
	}
	return record, err
}

type CompleteAttemptRequest struct {
	AttemptRequest
	ClaimID string
	State   contract.AttemptState
	Result  contract.AttemptResult
}

func (s *TaskService) CompleteReproductionAttempt(ctx context.Context, req CompleteAttemptRequest) (*contract.ReproductionAttempt, error) {
	record, err := s.changeAttempt(ctx, req.AttemptRequest, "reproduction_completed", struct {
		ID, Claim string
		State     contract.AttemptState
		Result    contract.AttemptResult
	}{req.AttemptID, req.ClaimID, req.State, req.Result}, true, func(_ *contract.Document, record *contract.ReproductionAttempt) error {
		if req.ClaimID != record.ClaimID {
			return contract.ErrOwnership
		}
		if !req.State.Terminal() || !contract.ValidAttemptResult(req.State, record.Runs, req.Result) {
			return contract.ErrInvalid
		}
		if record.State.Terminal() {
			if record.State != req.State || !reflect.DeepEqual(record.Result, req.Result) {
				return contract.ErrConflict
			}
			return nil
		}
		if record.State != contract.AttemptRunning && record.State != contract.AttemptUnknown {
			return contract.ErrConflict
		}
		record.State, record.Result, record.FinishedAt = req.State, req.Result, attemptTime()
		return nil
	})
	if s.attempts != nil {
		s.syncAttemptTraffic(ctx, req.TaskID, req.AttemptID, record)
	}
	return record, err
}

func (s *TaskService) changeAttempt(ctx context.Context, req AttemptRequest, kind string, semantics any, control bool, apply func(*contract.Document, *contract.ReproductionAttempt) error) (*contract.ReproductionAttempt, error) {
	if s.attempts == nil {
		return nil, public(contract.ErrRoleUnavailable)
	}
	if !validID(req.AttemptID) {
		return nil, public(contract.ErrInvalid)
	}
	var update contract.AttemptWrite
	r, err := s.mutateWithSave(ctx, req.Command, kind, semantics, control, func(doc *contract.Document) (string, error) {
		record, err := s.attempts.GetAttempt(ctx, req.TaskID, req.AttemptID)
		if err != nil {
			return "", err
		}
		if !attemptOwned(doc, record) {
			return "", contract.ErrPermission
		}
		if record.Epoch != s.epoch {
			return "", contract.ErrOwnership
		}
		update.ExpectedState, update.ExpectedClaimID = record.State, record.ClaimID
		if err := apply(doc, record); err != nil {
			return "", err
		}
		update.Attempt = *record
		setAttemptLinks(doc, record)
		refreshCleanup(doc)
		return record.ID, nil
	}, func(ctx context.Context, w contract.Write) (contract.Receipt, error) {
		update.Write = w
		return s.attempts.SaveAttempt(ctx, update)
	})
	if err != nil {
		return nil, err
	}
	return s.GetReproductionAttempt(ctx, req.TaskID, r.EntityID)
}

func setAttemptLinks(doc *contract.Document, record *contract.ReproductionAttempt) {
	action := doc.Actions[record.Owner.ActionID]
	resourceStatus := "reserved"
	switch record.State {
	case contract.AttemptReserved:
		action.Status = "accepted"
	case contract.AttemptRunning:
		action.Status, resourceStatus = "running", "active"
	case contract.AttemptUnknown:
		action.Status, resourceStatus = "unknown", "unknown"
	case contract.AttemptCompleted:
		action.Status, resourceStatus = "completed", "terminal"
	case contract.AttemptCancelled:
		action.Status, resourceStatus = "cancelled", "terminal"
	case contract.AttemptFailed, contract.AttemptInterrupted:
		action.Status, resourceStatus = "failed", "terminal"
	}
	doc.Actions[action.ID] = action
	for id, resource := range doc.Resources {
		if resource.ActionID == action.ID && resource.Kind == "reproduction" && resource.ResourceID == record.ID {
			resource.Status = resourceStatus
			doc.Resources[id] = resource
		}
	}
}

type WaitAttemptRequest struct {
	TaskID, AttemptID string
	Wait              time.Duration
}

// Wait is a bounded Go observation. Its cancellation changes no saved state.
func (s *TaskService) WaitReproductionAttempt(ctx context.Context, req WaitAttemptRequest) (*contract.ReproductionAttempt, error) {
	if req.Wait < 0 || req.Wait > 30*time.Second {
		return nil, public(contract.ErrInvalid)
	}
	record, err := s.GetReproductionAttempt(ctx, req.TaskID, req.AttemptID)
	if err != nil || record.State.Terminal() || req.Wait == 0 {
		return record, err
	}
	timer, ticker := time.NewTimer(req.Wait), time.NewTicker(50*time.Millisecond)
	defer timer.Stop()
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, public(ctx.Err())
		case <-timer.C:
			return record, nil
		case <-ticker.C:
			record, err = s.GetReproductionAttempt(ctx, req.TaskID, req.AttemptID)
			if err != nil || record.State.Terminal() {
				return record, err
			}
		}
	}
}

func attemptTime() time.Time { return time.Now().UTC().Round(time.Microsecond) }

func (s *TaskService) pendingReproductionAttempts(ctx context.Context, taskID string) (bool, error) {
	if s.attempts == nil {
		return false, nil
	}
	records, err := s.attempts.ListAttempts(ctx, taskID, contract.MaxTaskAttempts, 0)
	if err != nil {
		return false, err
	}
	for _, record := range records {
		if !record.State.Terminal() {
			return true, nil
		}
	}
	return false, nil
}

func (s *TaskService) requireAttemptTerminal(ctx context.Context, taskID, id string) error {
	if s.attempts == nil {
		return nil
	}
	record, err := s.attempts.GetAttempt(ctx, taskID, id)
	if errors.Is(err, contract.ErrNotFound) {
		return nil // Older task documents may contain unadapted legacy links.
	}
	if err != nil {
		return err
	}
	if !record.State.Terminal() {
		return contract.ErrConflict
	}
	return nil
}

func (s *TaskService) stopReproductionAttempts(ctx context.Context, taskID string) {
	if s.attempts == nil {
		return
	}
	records, err := s.attempts.ListAttempts(ctx, taskID, contract.MaxTaskAttempts, 0)
	if err != nil {
		return
	}
	for _, record := range records {
		if record.State.Terminal() {
			continue
		}
		for attempt := 0; attempt < 3 && ctx.Err() == nil; attempt++ {
			view, err := s.Get(ctx, taskID)
			if err != nil {
				return
			}
			_, err = s.CancelReproductionAttempt(ctx, AttemptRequest{Command: Command{TaskID: taskID, Key: "stop/attempt/" + record.ID, ExpectedRevision: view.Document.Task.Revision}, AttemptID: record.ID})
			if !errors.Is(err, contract.ErrConflict) {
				break
			}
		}
	}
}
