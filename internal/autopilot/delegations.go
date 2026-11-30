package autopilot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"time"

	"github.com/google/uuid"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
)

type AcceptDelegationRequest struct {
	Command
	PlanVersion int64
	StepID      string
	Execution   *contract.DelegationExecution
}

func (s *TaskService) AcceptDelegation(ctx context.Context, req AcceptDelegationRequest) (contract.Receipt, error) {
	var semantics any = struct {
		Plan int64
		Step string
	}{req.PlanVersion, req.StepID}
	if req.Execution != nil {
		provenance := *req.Execution
		provenance.ClaimID = "" // a retry's fresh nonce never changes semantic identity
		semantics = struct {
			Plan      int64
			Step      string
			Execution contract.DelegationExecution
		}{req.PlanVersion, req.StepID, provenance}
	}
	return s.mutate(ctx, req.Command, "delegation_accepted", semantics, false, func(doc *contract.Document) (string, error) {
		if doc.Task.State != contract.Running || req.PlanVersion != doc.Task.PlanVersion || !doc.Task.DeadlineAt.After(time.Now()) {
			return "", contract.ErrConflict
		}
		step, exists := doc.Steps[req.StepID]
		if !exists || !currentStep(doc, req.StepID) || stepContinued(doc, req.StepID) {
			return "", contract.ErrNotFound
		}
		if req.Execution != nil {
			if err := validateExecution(doc, req); err != nil {
				return "", err
			}
		}
		// Identity is a task step, even when a caller chooses a different retry key.
		for _, d := range doc.Delegations {
			if d.StepID == req.StepID {
				return d.ID, nil
			}
		}
		if hasUnknownWork(doc) {
			return "", contract.ErrConflict
		}
		for _, d := range doc.Delegations {
			if d.Status == "running" {
				return "", contract.ErrConflict
			}
		}
		if doc.Task.Usage.ChildLaunches >= doc.Task.Limits.ChildLaunches || len(doc.Delegations) >= 12 {
			return "", contract.ErrLimit
		}
		if step.Status != "pending" {
			return "", contract.ErrConflict
		}
		for _, dep := range step.DependsOn {
			if doc.Steps[dep].Status != "completed" {
				return "", contract.ErrConflict
			}
		}
		id := uuid.NewString()
		var provenance *contract.DelegationExecution
		if req.Execution != nil {
			owned := *req.Execution
			owned.Input = append(json.RawMessage(nil), owned.Input...)
			provenance = &owned
		}
		doc.Delegations[id] = contract.Delegation{ID: id, StepID: req.StepID, PlanVersion: req.PlanVersion, Epoch: s.epoch, Status: "running", Execution: provenance}
		step.Status = "running"
		doc.Steps[step.ID] = step
		doc.Task.Usage.ChildLaunches++
		return id, nil
	})
}

func validateExecution(doc *contract.Document, req AcceptDelegationRequest) error {
	e := req.Execution
	if !validID(e.ClaimID) || e.RoleID != doc.Steps[req.StepID].Role || e.BackendID != doc.Task.BackendID || !bounded(e.ModelIdentity, 512) || !digestString(e.ProfileSHA256) || !digestString(e.InputSHA256) {
		return contract.ErrInvalid
	}
	input, err := roles.ParseInput(e.RoleID, e.Input)
	if err != nil || input.TaskID != doc.Task.ID || input.PlanVersion != req.PlanVersion || input.StepID != req.StepID || input.Objective != doc.Steps[req.StepID].Objective {
		return contract.ErrInvalid
	}
	if input.TaskGoal != "" && input.TaskGoal != doc.Task.Goal {
		return contract.ErrInvalid
	}
	expectedContinuation, continuationErr := continuationInput(doc, req.StepID)
	if continuationErr != nil || !reflect.DeepEqual(input.Continuation, expectedContinuation) {
		return contract.ErrInvalid
	}
	var ref string
	for _, p := range doc.Plans {
		if p.Version == req.PlanVersion {
			ref = p.ConstraintsRef
		}
	}
	sum := sha256.Sum256(e.Input)
	if ref == "" || input.ConstraintsRef != ref || hex.EncodeToString(sum[:]) != e.InputSHA256 {
		return contract.ErrInvalid
	}
	return nil
}

func digestString(value string) bool {
	decoded, err := hex.DecodeString(value)
	return err == nil && len(decoded) == 32 && hex.EncodeToString(decoded) == value
}

func currentStep(doc *contract.Document, id string) bool {
	for _, p := range doc.Plans {
		if p.Version == doc.Task.PlanVersion {
			for _, step := range p.Steps {
				if step.ID == id {
					return true
				}
			}
		}
	}
	return false
}

type CompleteDelegationRequest struct {
	Command
	DelegationID string
	Status       string // completed, partial, needs_input, failed, cancelled, interrupted
	Result       *contract.RoleResult
	DispatchID   string
	Failure      *contract.RoleFailure
}

func (s *TaskService) CompleteDelegation(ctx context.Context, req CompleteDelegationRequest) (contract.Receipt, error) {
	var semantics any = struct {
		ID, Status string
		Result     *contract.RoleResult
	}{req.DelegationID, req.Status, req.Result}
	if req.DispatchID != "" {
		semantics = struct {
			ID, Status, Dispatch string
			Result               *contract.RoleResult
			Failure              *contract.RoleFailure
		}{req.DelegationID, req.Status, req.DispatchID, req.Result, req.Failure}
	}
	return s.mutate(ctx, req.Command, "delegation_completed", semantics, true, func(doc *contract.Document) (string, error) {
		d, exists := doc.Delegations[req.DelegationID]
		if !exists {
			return "", contract.ErrNotFound
		}
		if d.Epoch != s.epoch || d.Status != "running" {
			return "", contract.ErrConflict
		}
		if d.Execution != nil && (!s.admittedControl(ctx) || req.DispatchID != d.Execution.ClaimID) {
			return "", contract.ErrPermission
		}
		if req.Failure != nil && (!validRoleFailure(req.Failure) || req.Status == "completed" || req.Status == "partial" || req.Status == "needs_input") {
			return "", contract.ErrInvalid
		}
		if req.Status != "completed" && req.Status != "partial" && req.Status != "needs_input" && req.Status != "failed" && req.Status != "cancelled" && req.Status != "interrupted" {
			return "", contract.ErrInvalid
		}
		if req.Status == "completed" || req.Status == "partial" || req.Status == "needs_input" {
			if err := validateRoleResult(req.Result, req.Status); err != nil {
				return "", err
			}
			if d.Execution != nil && roles.ValidateResult(d.Execution.RoleID, req.Result) != nil {
				return "", contract.ErrRoleResult
			}
		} else if req.Result != nil {
			return "", contract.ErrInvalid
		}
		if d.Execution != nil && req.Status == "completed" && stepHasWork(doc, d.StepID) && !s.fuzzerStartedReady(doc, d.StepID, req.Result) {
			return "", contract.ErrConflict
		}
		if d.Execution != nil && d.Execution.RoleID == "fuzzer" && req.Status == "completed" {
			data, _ := roles.DecodeData("fuzzer", req.Result.Data)
			if data.(*roles.FuzzerData).CompletionCondition == "run_started" && !s.fuzzerStartedReady(doc, d.StepID, req.Result) {
				return "", contract.ErrRoleResult
			}
		}
		step := doc.Steps[d.StepID]
		if doc.Task.State == contract.Stopping || doc.Task.State.Terminal() {
			d.Status, step.Status = "cancelled", "cancelled"
			d.Result = nil
			d.Failure = &contract.RoleFailure{Code: "INTERRUPTED", Message: "Role execution was cancelled"}
		} else {
			d.Status, d.Result, step.Status = req.Status, req.Result, req.Status
			d.Failure = req.Failure
			if req.Status == "needs_input" {
				if len(doc.Messages)+unansweredQuestions(doc)+2*len(req.Result.Questions) > contract.MaxMessages {
					return "", contract.ErrLimit
				}
				for _, text := range req.Result.Questions {
					doc.Messages = append(doc.Messages, contract.Message{ID: uuid.NewString(), Kind: "question", Text: text, OriginDelegationID: d.ID})
				}
				doc.Task.State = contract.WaitingUser
			}
		}
		if d.Execution != nil && d.Status != "completed" {
			markStepWorkUnknown(doc, d.StepID)
		}
		d.CleanupPending = stepHasWork(doc, d.StepID)
		doc.Delegations[d.ID], doc.Steps[step.ID] = d, step
		return d.ID, nil
	})
}

func validRoleFailure(f *contract.RoleFailure) bool {
	if !bounded(f.Message, 512) {
		return false
	}
	switch f.Code {
	case "PERMISSION_DENIED", "BUDGET_EXHAUSTED", "BACKEND_UNAVAILABLE", "INPUTS_UNAVAILABLE", "INVALID_ROLE_RESULT", "OPERATION_FAILED", "INTERRUPTED", "MODEL_CONTEXT_LIMIT", "NO_PLAN_PROGRESS", "NO_READ_PROGRESS", "REPORTING_INCOMPLETE":
		return true
	}
	return contract.ModelFailure(f.Code) != nil
}

func stepHasWork(doc *contract.Document, stepID string) bool {
	for _, a := range doc.Actions {
		if a.StepID == stepID && !terminalAction(a.Status) {
			return true
		}
	}
	for _, r := range doc.Resources {
		if doc.Actions[r.ActionID].StepID == stepID && !terminalResource(r.Status) {
			return true
		}
	}
	return false
}

func markStepWorkUnknown(doc *contract.Document, stepID string) {
	for id, a := range doc.Actions {
		if a.StepID == stepID && !terminalAction(a.Status) {
			a.Status = "unknown"
			doc.Actions[id] = a
		}
	}
	for id, r := range doc.Resources {
		if doc.Actions[r.ActionID].StepID == stepID && !terminalResource(r.Status) {
			r.Status = "unknown"
			doc.Resources[id] = r
		}
	}
}

func refreshCleanup(doc *contract.Document) {
	for id, d := range doc.Delegations {
		if d.Execution != nil && d.Status != "running" {
			d.CleanupPending = stepHasWork(doc, d.StepID)
			doc.Delegations[id] = d
		}
	}
}

func validateRoleResult(result *contract.RoleResult, status string) error {
	if result == nil || result.SchemaVersion != 1 || !bounded(result.Summary, 4096) || !objectJSON(result.Data, 32<<10) || result.Limitations == nil || result.Questions == nil || len(result.Limitations) > 16 || len(result.Questions) > 8 {
		return contract.ErrInvalid
	}
	want := map[string]string{"completed": "ready", "partial": "partial", "needs_input": "needs_input"}[status]
	if result.Outcome != want || status == "partial" && len(result.Limitations) == 0 || status == "needs_input" && len(result.Questions) == 0 {
		return contract.ErrInvalid
	}
	for _, group := range [][]string{result.Limitations, result.Questions} {
		for _, item := range group {
			if !bounded(item, 2048) {
				return contract.ErrInvalid
			}
		}
	}
	encoded, err := json.Marshal(result)
	if err != nil || len(encoded) > 32<<10 {
		return contract.ErrInvalid
	}
	return nil
}

type AcceptActionRequest struct {
	Command
	StepID string
	Kind   string
}

func (s *TaskService) AcceptAction(ctx context.Context, req AcceptActionRequest) (contract.Receipt, error) {
	return s.mutate(ctx, req.Command, "action_accepted", struct{ Step, Kind string }{req.StepID, req.Kind}, false, func(doc *contract.Document) (string, error) {
		if doc.Task.State != contract.Running || !doc.Task.DeadlineAt.After(time.Now()) || !actionKind(req.Kind) {
			return "", contract.ErrInvalid
		}
		if hasUnknownWork(doc) {
			return "", contract.ErrConflict
		}
		if len(doc.Actions) >= contract.MaxActions {
			return "", contract.ErrLimit
		}
		running := false
		for _, d := range doc.Delegations {
			if d.StepID == req.StepID && d.Status == "running" && d.Epoch == s.epoch {
				running = true
			}
		}
		if !running {
			return "", contract.ErrConflict
		}
		id := uuid.NewString()
		doc.Actions[id] = contract.Action{ID: id, StepID: req.StepID, Kind: req.Kind, RequestKey: uuid.NewString(), Status: "accepted"}
		return id, nil
	})
}

func actionKind(kind string) bool {
	return kind == "campaign_create" || kind == "campaign_start" || kind == "campaign_stop" || kind == "reproduce" || kind == "reproduction_stop"
}

type AttachResourceRequest struct {
	Command
	ActionID, Kind, ResourceID, RunID string
}

func (s *TaskService) AttachResource(ctx context.Context, req AttachResourceRequest) (contract.Receipt, error) {
	return s.mutate(ctx, req.Command, "resource_attached", struct{ Action, Kind, Resource, Run string }{req.ActionID, req.Kind, req.ResourceID, req.RunID}, true, func(doc *contract.Document) (string, error) {
		action, exists := doc.Actions[req.ActionID]
		if !exists {
			return "", contract.ErrNotFound
		}
		if !validID(req.ResourceID) || req.RunID != "" && !validID(req.RunID) || req.Kind != "operation" && req.Kind != "campaign" && req.Kind != "run" && req.Kind != "reproduction" {
			return "", contract.ErrInvalid
		}
		if action.Status != "accepted" && action.Status != "running" && action.Status != "unknown" {
			return "", contract.ErrConflict
		}
		for _, resource := range doc.Resources {
			if resource.Kind == req.Kind && resource.ResourceID == req.ResourceID && resource.RunID == req.RunID {
				if resource.ActionID != req.ActionID {
					return "", contract.ErrConflict
				}
				return resource.ID, nil
			}
		}
		attached := 0
		for _, resource := range doc.Resources {
			if resource.ActionID == req.ActionID {
				attached++
			}
		}
		if attached >= 2 {
			return "", contract.ErrLimit
		}
		if len(doc.Resources) >= contract.MaxResources {
			return "", contract.ErrLimit
		}
		id := uuid.NewString()
		doc.Resources[id] = contract.Resource{ID: id, ActionID: req.ActionID, Kind: req.Kind, ResourceID: req.ResourceID, RunID: req.RunID, Status: "reserved"}
		action.Status = "running"
		doc.Actions[action.ID] = action
		return id, nil
	})
}

type SettleRequest struct {
	Command
	EntityID, Status string
}

func (s *TaskService) SettleResource(ctx context.Context, req SettleRequest) (contract.Receipt, error) {
	return s.mutate(ctx, req.Command, "resource_settled", struct{ ID, Status string }{req.EntityID, req.Status}, true, func(doc *contract.Document) (string, error) {
		r, exists := doc.Resources[req.EntityID]
		if !exists {
			return "", contract.ErrNotFound
		}
		if !resourceStatus(req.Status) || terminalResource(r.Status) && r.Status != req.Status || req.Status == "reserved" && r.Status != "reserved" {
			return "", contract.ErrConflict
		}
		if r.Kind == "reproduction" && terminalResource(req.Status) {
			if err := s.requireAttemptTerminal(ctx, doc.Task.ID, r.ResourceID); err != nil {
				return "", err
			}
		}
		r.Status = req.Status
		doc.Resources[r.ID] = r
		refreshCleanup(doc)
		return r.ID, nil
	})
}

func (s *TaskService) SettleAction(ctx context.Context, req SettleRequest) (contract.Receipt, error) {
	return s.mutate(ctx, req.Command, "action_settled", struct{ ID, Status string }{req.EntityID, req.Status}, true, func(doc *contract.Document) (string, error) {
		a, exists := doc.Actions[req.EntityID]
		if !exists {
			return "", contract.ErrNotFound
		}
		if !actionStatus(req.Status) || terminalAction(a.Status) && a.Status != req.Status || req.Status == "accepted" && a.Status != "accepted" {
			return "", contract.ErrConflict
		}
		if a.Kind == "reproduce" && terminalAction(req.Status) {
			for _, resource := range doc.Resources {
				if resource.ActionID == a.ID && resource.Kind == "reproduction" {
					if err := s.requireAttemptTerminal(ctx, doc.Task.ID, resource.ResourceID); err != nil {
						return "", err
					}
				}
			}
		}
		a.Status = req.Status
		doc.Actions[a.ID] = a
		refreshCleanup(doc)
		return a.ID, nil
	})
}

func actionStatus(s string) bool {
	return s == "accepted" || s == "running" || s == "unknown" || terminalAction(s)
}
func terminalAction(s string) bool { return s == "completed" || s == "failed" || s == "cancelled" }
func resourceStatus(s string) bool {
	return s == "reserved" || s == "active" || s == "unknown" || terminalResource(s)
}
func terminalResource(s string) bool { return s == "terminal" }

func hasUnknownWork(doc *contract.Document) bool {
	for _, a := range doc.Actions {
		if a.Status == "unknown" {
			return true
		}
	}
	for _, r := range doc.Resources {
		if r.Status == "unknown" {
			return true
		}
	}
	return false
}
