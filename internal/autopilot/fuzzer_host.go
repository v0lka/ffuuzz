package autopilot

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"strings"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
)

type FuzzerHost struct {
	service *TaskService
	ports   FuzzerPorts
	options FuzzerOptions
}

func NewFuzzerHost(service *TaskService, ports FuzzerPorts, options FuzzerOptions) (*FuzzerHost, error) {
	if service == nil || ports.Input == nil || ports.ValidateDraft == nil || ports.Create == nil || ports.Start == nil || ports.Operation == nil || ports.Run == nil || ports.Findings == nil || ports.Stop == nil {
		return nil, contract.ErrInvalid
	}
	if options.PollInterval == 0 {
		options.PollInterval = 200 * time.Millisecond
	}
	if options.MaxWait == 0 {
		options.MaxWait = 24 * time.Hour
	}
	if options.CleanupTimeout == 0 {
		options.CleanupTimeout = 3 * time.Second
	}
	if options.PollInterval < time.Millisecond || options.PollInterval > time.Second || options.MaxWait < options.PollInterval || options.MaxWait > 24*time.Hour || options.CleanupTimeout < time.Millisecond || options.CleanupTimeout > 30*time.Second {
		return nil, contract.ErrInvalid
	}
	return &FuzzerHost{service: service, ports: ports, options: options}, nil
}

func (h *FuzzerHost) Prepare(ctx context.Context, preparation RolePreparation) (roles.RoleInput, error) {
	if preparation.Step.Role != "fuzzer" {
		return roles.RoleInput{}, contract.ErrRoleUnavailable
	}
	input, err := h.service.ResolveStepInput(ctx, preparation.Task.ID, preparation.Plan.Version, preparation.Step.ID)
	if err != nil {
		return roles.RoleInput{}, err
	}
	binding := RoleBinding{TaskID: preparation.Task.ID, StepID: preparation.Step.ID, RoleID: "fuzzer", PlanVersion: preparation.Plan.Version, Input: roles.Input{SchemaVersion: 1, TaskID: preparation.Task.ID, StepID: preparation.Step.ID, RoleID: "fuzzer", PlanVersion: preparation.Plan.Version, Objective: preparation.Step.Objective, ConstraintsRef: preparation.Plan.ConstraintsRef, Input: input}}
	info, err := h.ports.Input(ctx, binding)
	if err != nil {
		return roles.RoleInput{}, err
	}
	if !fuzzerRefs(info.OperationRefs) || len(info.OperationRefs) == 0 {
		return roles.RoleInput{}, contract.ErrPermission
	}
	return input, nil
}

func (h *FuzzerHost) state(ctx context.Context, binding RoleBinding) (*contract.View, contract.FuzzerStep, error) {
	v, err := h.service.Get(ctx, binding.TaskID)
	if err != nil {
		return nil, contract.FuzzerStep{}, err
	}
	d, ok := v.Document.Delegations[binding.DelegationID]
	if !ok || binding.RoleID != "fuzzer" || d.StepID != binding.StepID || d.Epoch != h.service.epoch || d.Execution == nil || d.Execution.RoleID != "fuzzer" || d.PlanVersion != binding.PlanVersion {
		return nil, contract.FuzzerStep{}, contract.ErrPermission
	}
	return v, v.Document.FuzzerSteps[binding.StepID], nil
}

func fuzzerRefs(refs []string) bool {
	if refs == nil || len(refs) > 64 {
		return false
	}
	seen := map[string]bool{}
	for _, ref := range refs {
		if !validID(ref) || seen[ref] {
			return false
		}
		seen[ref] = true
	}
	return true
}

func fuzzerDigest(raw []byte) string { sum := sha256.Sum256(raw); return hex.EncodeToString(sum[:]) }

func (h *FuzzerHost) freeze(ctx context.Context, binding RoleBinding, request FuzzerDraftRequest) (contract.FuzzerStep, error) {
	v, old, err := h.state(ctx, binding)
	if err != nil {
		return old, err
	}
	if !fuzzerRefs(request.OperationRefs) || len(request.OperationRefs) == 0 || request.MaxTests < 1 || int64(request.MaxTests) > v.Document.Task.Limits.TargetAttempts || request.Workers < 1 || int64(request.Workers) > v.Document.Task.Limits.Concurrency || request.RPS < 1 || int64(request.RPS) > v.Document.Task.Limits.Rate || request.DurationSeconds < 1 || int64(request.DurationSeconds) > v.Document.Task.Limits.DurationSeconds || len(request.MutationCategories) == 0 || len(request.MutationCategories) > 4 {
		return old, contract.ErrInvalid
	}
	categories := map[string]bool{}
	for _, category := range request.MutationCategories {
		if categories[category] {
			return old, contract.ErrInvalid
		}
		switch category {
		case "path_query", "headers", "json_body", "params":
		default:
			return old, contract.ErrInvalid
		}
		categories[category] = true
	}
	raw, _ := json.Marshal(request)
	requestHash := fuzzerDigest(raw)
	if len(old.Draft) > 0 {
		if old.RequestSHA256 != requestHash {
			return old, contract.ErrConflict
		}
		return old, nil
	}
	info, err := h.ports.Input(ctx, binding)
	if err != nil {
		return old, err
	}
	allowed := map[string]bool{}
	for _, ref := range info.OperationRefs {
		allowed[ref] = true
	}
	for _, ref := range request.OperationRefs {
		if !allowed[ref] {
			return old, contract.ErrPermission
		}
	}
	draft, err := h.ports.ValidateDraft(ctx, binding, request)
	if err != nil {
		return old, err
	}
	if !objectJSON(draft.Content, 64<<10) || !reflect.DeepEqual(draft.OperationRefs, request.OperationRefs) || !fuzzerCredentials(draft.CredentialRefs) {
		return old, contract.ErrInvalid
	}
	_, err = h.service.plannerCommand(ctx, binding.TaskID, "fuzzer-draft:"+binding.StepID, func(command Command) (contract.Receipt, error) {
		return h.service.mutate(ctx, command, "fuzzer_draft_frozen", struct{ Step, Hash string }{binding.StepID, requestHash}, false, func(doc *contract.Document) (string, error) {
			if doc.Task.State != contract.Running || doc.Delegations[binding.DelegationID].Status != "running" {
				return "", contract.ErrConflict
			}
			if doc.FuzzerSteps == nil {
				doc.FuzzerSteps = map[string]contract.FuzzerStep{}
			}
			if existing := doc.FuzzerSteps[binding.StepID]; len(existing.Draft) > 0 {
				if existing.RequestSHA256 != requestHash {
					return "", contract.ErrConflict
				}
				return binding.StepID, nil
			}
			doc.FuzzerSteps[binding.StepID] = contract.FuzzerStep{StepID: binding.StepID, Draft: bytes.Clone(draft.Content), DraftSHA256: fuzzerDigest(draft.Content), RequestSHA256: requestHash, OperationRefs: append([]string{}, draft.OperationRefs...), CredentialRefs: append([]string{}, draft.CredentialRefs...)}
			return binding.StepID, nil
		})
	})
	if err != nil {
		return old, err
	}
	_, state, err := h.state(ctx, binding)
	return state, err
}

func frozenFuzzer(state contract.FuzzerStep) (FuzzerFrozenDraft, error) {
	if !objectJSON(state.Draft, 64<<10) || fuzzerDigest(state.Draft) != state.DraftSHA256 || !fuzzerRefs(state.OperationRefs) || len(state.OperationRefs) == 0 || !fuzzerCredentials(state.CredentialRefs) {
		return FuzzerFrozenDraft{}, contract.ErrPermission
	}
	return FuzzerFrozenDraft{Content: bytes.Clone(state.Draft), OperationRefs: append([]string{}, state.OperationRefs...), CredentialRefs: append([]string{}, state.CredentialRefs...)}, nil
}

func (h *FuzzerHost) action(ctx context.Context, binding RoleBinding, kind string) (contract.Action, error) {
	r, err := h.service.plannerCommand(ctx, binding.TaskID, "fuzzer-action:"+binding.StepID+":"+kind, func(command Command) (contract.Receipt, error) {
		return h.service.AcceptAction(ctx, AcceptActionRequest{Command: command, StepID: binding.StepID, Kind: kind})
	})
	if err != nil {
		return contract.Action{}, err
	}
	v, err := h.service.Get(ctx, binding.TaskID)
	if err != nil {
		return contract.Action{}, err
	}
	a, ok := v.Document.Actions[r.EntityID]
	if !ok || a.StepID != binding.StepID || a.Kind != kind {
		return contract.Action{}, contract.ErrConflict
	}
	return a, nil
}

func (h *FuzzerHost) attach(ctx context.Context, taskID string, action contract.Action, kind, id, runID string) (string, error) {
	r, err := h.service.plannerCommand(ctx, taskID, "fuzzer-link:"+action.ID+":"+kind, func(command Command) (contract.Receipt, error) {
		return h.service.AttachResource(ctx, AttachResourceRequest{Command: command, ActionID: action.ID, Kind: kind, ResourceID: id, RunID: runID})
	})
	return r.EntityID, err
}

func (h *FuzzerHost) update(ctx context.Context, binding RoleBinding, key string, semantics any, change func(*contract.FuzzerStep) error) error {
	_, err := h.service.plannerCommand(ctx, binding.TaskID, key, func(command Command) (contract.Receipt, error) {
		return h.service.mutate(ctx, command, "fuzzer_observation_updated", semantics, true, func(doc *contract.Document) (string, error) {
			state, ok := doc.FuzzerSteps[binding.StepID]
			if !ok {
				return "", contract.ErrNotFound
			}
			if err := change(&state); err != nil {
				return "", err
			}
			doc.FuzzerSteps[binding.StepID] = state
			return binding.StepID, nil
		})
	})
	return err
}

func (h *FuzzerHost) create(ctx context.Context, binding RoleBinding) (FuzzerOperation, error) {
	_, state, err := h.state(ctx, binding)
	if err != nil {
		return FuzzerOperation{}, err
	}
	draft, err := frozenFuzzer(state)
	if err != nil {
		return FuzzerOperation{}, err
	}
	action, err := h.action(ctx, binding, "campaign_create")
	if err != nil {
		return FuzzerOperation{}, err
	}
	if state.CreateOperationID != "" {
		return h.waitCreate(ctx, binding, state.CreateOperationID)
	}
	op, err := h.ports.Create(ctx, binding, action, draft)
	if err != nil {
		return op, err
	}
	if !validID(op.ID) || !validID(op.CampaignID) {
		return op, contract.ErrInvalid
	}
	if _, err = h.attach(ctx, binding.TaskID, action, "operation", op.ID, ""); err != nil {
		return op, err
	}
	if _, err = h.attach(ctx, binding.TaskID, action, "campaign", op.CampaignID, ""); err != nil {
		return op, err
	}
	err = h.update(ctx, binding, "fuzzer-created:"+binding.StepID, struct{ Operation, Campaign string }{op.ID, op.CampaignID}, func(s *contract.FuzzerStep) error {
		if s.CampaignID != "" && (s.CampaignID != op.CampaignID || s.CreateOperationID != op.ID) {
			return contract.ErrConflict
		}
		s.CreateOperationID, s.CampaignID = op.ID, op.CampaignID
		return nil
	})
	if err != nil {
		return op, err
	}
	return h.waitCreate(ctx, binding, op.ID)
}

func (h *FuzzerHost) start(ctx context.Context, binding RoleBinding) (FuzzerOperation, error) {
	_, state, err := h.state(ctx, binding)
	if err != nil {
		return FuzzerOperation{}, err
	}
	draft, err := frozenFuzzer(state)
	if err != nil {
		return FuzzerOperation{}, err
	}
	if state.CreateOperationID == "" || state.CampaignID == "" {
		return FuzzerOperation{}, contract.ErrConflict
	}
	created, err := h.ports.Operation(ctx, state.CreateOperationID)
	if err != nil {
		return FuzzerOperation{}, err
	}
	if created.Status != "COMPLETED" || created.CampaignID != state.CampaignID {
		return FuzzerOperation{}, contract.ErrConflict
	}
	if err = h.settleCreate(ctx, binding, created); err != nil {
		return FuzzerOperation{}, err
	}
	action, err := h.action(ctx, binding, "campaign_start")
	if err != nil {
		return FuzzerOperation{}, err
	}
	if state.StartOperationID != "" {
		if err = h.ensureObserver(ctx, binding); err != nil {
			return FuzzerOperation{}, err
		}
		return h.ports.Operation(ctx, state.StartOperationID)
	}
	link := func(job context.Context, operationID, runID string) (string, error) {
		if !validID(operationID) || !validID(runID) {
			return "", contract.ErrInvalid
		}
		view, _, checkErr := h.state(job, binding)
		if checkErr != nil {
			return "", checkErr
		}
		if view.StopRequested || view.Document.Delegations[binding.DelegationID].Status != "running" || view.Document.Task.State != contract.Running {
			return "", contract.ErrPermission
		}
		if _, err := h.attach(job, binding.TaskID, action, "operation", operationID, ""); err != nil {
			return "", err
		}
		resourceID, err := h.attach(job, binding.TaskID, action, "run", state.CampaignID, runID)
		if err != nil {
			return "", err
		}
		err = h.update(job, binding, "fuzzer-started:"+binding.StepID, struct{ Operation, Run string }{operationID, runID}, func(s *contract.FuzzerStep) error {
			if s.RunID != "" && (s.RunID != runID || s.StartOperationID != operationID) {
				return contract.ErrConflict
			}
			s.StartOperationID, s.RunID, s.ObservationPending = operationID, runID, true
			return nil
		})
		if err != nil {
			return "", err
		}
		if err = h.ensureObserver(job, binding); err != nil {
			return "", err
		}
		return resourceID, nil
	}
	before := func(job context.Context, operationID, runID string) (context.Context, error) {
		resourceID, err := link(job, operationID, runID)
		if err != nil {
			return nil, err
		}
		return h.service.BindTraffic(job, binding.TaskID, resourceID, draft.CredentialRefs)
	}
	op, err := h.ports.Start(ctx, binding, action, draft, state.CampaignID, before)
	if err != nil {
		return op, err
	}
	if !validID(op.ID) || !validID(op.RunID) || op.CampaignID != state.CampaignID {
		return op, contract.ErrInvalid
	}
	if _, err = link(ctx, op.ID, op.RunID); err != nil {
		return op, err
	}
	// A queued application receipt can precede its Prepare hook; the hook alone
	// attaches ownership and opens traffic admission before dispatch.
	return op, nil
}

func (h *FuzzerHost) settle(ctx context.Context, taskID, entityID, status string, resource bool) error {
	_, err := h.service.plannerCommand(ctx, taskID, "fuzzer-settle:"+entityID+":"+status, func(command Command) (contract.Receipt, error) {
		req := SettleRequest{Command: command, EntityID: entityID, Status: status}
		if resource {
			return h.service.SettleResource(ctx, req)
		}
		return h.service.SettleAction(ctx, req)
	})
	return err
}

func (h *FuzzerHost) settleCreate(ctx context.Context, binding RoleBinding, op FuzzerOperation) error {
	if !fuzzerOperationTerminal(op.Status) {
		return nil
	}
	return h.settleOperationLinks(ctx, binding, "campaign_create", op.Status)
}

// Creation and terminal observation settle the same owned links. Their callers
// retain separate completion gates and run-observation state.
func (h *FuzzerHost) settleOperationLinks(ctx context.Context, binding RoleBinding, kind, operationStatus string) error {
	v, err := h.service.Get(ctx, binding.TaskID)
	if err != nil {
		return err
	}
	for _, a := range v.Document.Actions {
		if a.StepID == binding.StepID && a.Kind == kind {
			for _, r := range v.Document.Resources {
				if r.ActionID == a.ID && !terminalResource(r.Status) {
					if err = h.settle(ctx, binding.TaskID, r.ID, "terminal", true); err != nil {
						return err
					}
				}
			}
			if !terminalAction(a.Status) {
				status := "completed"
				if operationStatus != "COMPLETED" {
					status = "failed"
				}
				if err = h.settle(ctx, binding.TaskID, a.ID, status, false); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func fuzzerOperationTerminal(status string) bool {
	return status == "COMPLETED" || status == "FAILED" || status == "INTERRUPTED"
}
func fuzzerRunTerminal(status string) bool {
	return status == "FINISHED" || status == "STOPPED" || status == "FAILED"
}

func (h *FuzzerHost) Cleanup(ctx context.Context, binding RoleBinding) error {
	if err := h.restoreLinks(ctx, binding); err != nil {
		return err
	}
	_, state, err := h.state(ctx, binding)
	if err != nil {
		return err
	}
	if state.RunID != "" {
		if err = h.ports.Stop(ctx, state.CampaignID, state.RunID); err != nil {
			return err
		}
		terminal := cloneRoleBinding(binding)
		terminal.Input.Input.CompletionCondition = "run_terminal"
		_, _, err = h.observe(ctx, terminal, true)
		return err
	}
	if state.CreateOperationID != "" {
		_, err = h.waitCreate(ctx, binding, state.CreateOperationID)
		return err
	}
	return nil
}

// ValidateResult is factual: model-provided IDs never create ownership.
func (h *FuzzerHost) ValidateResult(ctx context.Context, binding RoleBinding, result *contract.RoleResult) error {
	if result == nil || roles.ValidateResult("fuzzer", result) != nil {
		return contract.ErrRoleResult
	}
	decoded, _ := roles.DecodeData("fuzzer", result.Data)
	data := decoded.(*roles.FuzzerData)
	_, state, err := h.state(ctx, binding)
	if err != nil {
		return err
	}
	if data.CompletionCondition != binding.Input.Input.CompletionCondition {
		return contract.ErrRoleResult
	}
	allowedOperations := map[string]bool{state.CreateOperationID: true, state.StartOperationID: true}
	for _, ref := range data.OperationRefs {
		if !allowedOperations[ref] {
			return contract.ErrRoleResult
		}
	}
	if len(data.StatisticsRefs) > 0 && !reflect.DeepEqual(data.StatisticsRefs, []string{state.RunID}) {
		return contract.ErrRoleResult
	}
	if len(data.CampaignRefs) > 0 && (!reflect.DeepEqual(data.CampaignRefs, []string{state.CampaignID})) {
		return contract.ErrRoleResult
	}
	if len(data.RunRefs) > 0 && (!reflect.DeepEqual(data.RunRefs, []string{state.RunID})) {
		return contract.ErrRoleResult
	}
	if result.Outcome == "ready" {
		if len(data.CampaignRefs) != 1 || len(data.RunRefs) != 1 {
			return contract.ErrRoleResult
		}
		op, run, err := h.observe(ctx, binding, false)
		if err != nil {
			return err
		}
		if op.Status != "COMPLETED" {
			return contract.ErrRoleResult
		}
		if data.CompletionCondition == "run_terminal" {
			if run.Status != "FINISHED" {
				return contract.ErrRoleResult
			}
		} else {
			if !run.Started || run.Status == "STOPPED" || run.Status == "FAILED" {
				return contract.ErrRoleResult
			}
			if err = h.ensureObserver(ctx, binding); err != nil {
				return err
			}
		}
	}
	if len(data.FindingRefs) > 0 {
		if h.ports.VerifyFindingRefs != nil {
			return h.ports.VerifyFindingRefs(ctx, state.CampaignID, state.RunID, append([]string{}, data.FindingRefs...))
		}
		wanted := map[string]bool{}
		for _, ref := range data.FindingRefs {
			wanted[ref] = true
		}
		for offset, pages := 0, 0; len(wanted) > 0 && pages < 64; pages++ {
			page, err := h.ports.Findings(ctx, state.CampaignID, state.RunID, offset, 16)
			if err != nil {
				return err
			}
			if !fuzzerRefs(page.FindingRefs) || page.Offset != offset {
				return contract.ErrRoleResult
			}
			for _, ref := range page.FindingRefs {
				delete(wanted, ref)
			}
			if !page.More {
				break
			}
			if page.NextOffset <= offset {
				return contract.ErrRoleResult
			}
			offset = page.NextOffset
		}
		if len(wanted) > 0 {
			return contract.ErrRoleResult
		}
	}
	return nil
}

func fuzzerCredentials(refs []string) bool {
	if refs == nil || len(refs) > 64 {
		return false
	}
	seen := map[string]bool{}
	for _, ref := range refs {
		if !bounded(ref, 128) || seen[ref] {
			return false
		}
		seen[ref] = true
		for _, c := range ref {
			allowed := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("._:-", c)
			if !allowed {
				return false
			}
		}
	}
	return true
}

// Output identities come from the owned journal. Catalog operation_refs select
// HTTP inputs and belong to a different namespace. No outcome/finding is inferred.
type fuzzerResultReferences struct {
	OperationRefs       []string `json:"background_operation_refs"`
	CampaignRefs        []string `json:"campaign_refs"`
	RunRefs             []string `json:"run_refs"`
	StatisticsRefs      []string `json:"statistics_refs"`
	CompletionCondition string   `json:"completion_condition"`
}

func (h *FuzzerHost) resultReferences(ctx context.Context, binding RoleBinding) (fuzzerResultReferences, error) {
	refs := fuzzerResultReferences{OperationRefs: []string{}, CampaignRefs: []string{}, RunRefs: []string{}, StatisticsRefs: []string{}, CompletionCondition: binding.Input.Input.CompletionCondition}
	_, state, err := h.state(ctx, binding)
	if err != nil {
		return refs, err
	}
	for _, id := range []string{state.CreateOperationID, state.StartOperationID} {
		if id != "" && (len(refs.OperationRefs) == 0 || refs.OperationRefs[0] != id) {
			refs.OperationRefs = append(refs.OperationRefs, id)
		}
	}
	if state.CampaignID != "" {
		refs.CampaignRefs = append(refs.CampaignRefs, state.CampaignID)
	}
	if state.RunID != "" {
		refs.RunRefs = append(refs.RunRefs, state.RunID)
		refs.StatisticsRefs = append(refs.StatisticsRefs, state.RunID)
	}
	return refs, nil
}
