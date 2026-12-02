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
	"github.com/v0lka/sp4rk/agent"
	"github.com/v0lka/sp4rk/tools"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
)

// Ports bind only selected, redacted inputs and task-scoped tools. Prepare and
// Tools must perform no effects. ValidateResult verifies every factual reference
// and required postcondition against authoritative data. It is effect-free and
// may run before native finish, then again before commit. Cleanup only cancels
// and reconciles this binding's existing work, never asks a model for decisions.
// Orphan cleanup may have no readable Input; journal identities still fence its work.
type RolePorts struct {
	Model          func(context.Context, string, int) (RoleModel, error)
	Prepare        func(context.Context, RolePreparation) (roles.RoleInput, error)
	Tools          func(context.Context, RoleBinding) ([]tools.Tool, error)
	ValidateResult func(context.Context, RoleBinding, *contract.RoleResult) error
	Cleanup        func(context.Context, RoleBinding) error
}

type RoleModel struct {
	Caller        agent.LLMCaller
	ModelIdentity string
	OutputTokens  int
	ContextTokens int
}

type RolePreparation struct {
	Task contract.Task
	Step contract.Step
	Plan contract.Plan
}

type RoleBinding struct {
	TaskID, DelegationID, StepID, RoleID string
	PlanVersion                          int64
	Input                                roles.Input
}

type RoleFactoryOptions struct {
	ContextTokens  int
	CleanupTimeout time.Duration
}

type RoleFactory struct {
	service  *TaskService
	ports    RolePorts
	options  RoleFactoryOptions
	profiles map[string]roles.Profile
}

type roleRun struct {
	id          string
	done        chan struct{}
	reconciling bool
	err         error // written before done closes; observers read only after close
}

type DelegateRoleRequest struct {
	TaskID      string
	PlanVersion int64
	StepID      string
}

type DelegationObservation struct {
	DelegationID   string                `json:"delegation_id"`
	StepID         string                `json:"step_id"`
	RoleID         string                `json:"role_id"`
	Status         string                `json:"status"`
	Summary        string                `json:"summary"`
	ResultRef      *string               `json:"result_ref"`
	Limitations    []string              `json:"limitations"`
	Error          *contract.RoleFailure `json:"error"`
	CleanupPending bool                  `json:"cleanup_pending"`
}

func NewRoleFactory(service *TaskService, ports RolePorts, options RoleFactoryOptions) (*RoleFactory, error) {
	if service == nil || ports.Model == nil || ports.Prepare == nil || ports.Tools == nil || ports.ValidateResult == nil || ports.Cleanup == nil || options.ContextTokens <= 0 || options.ContextTokens > 2_000_000 {
		return nil, public(contract.ErrInvalid)
	}
	if options.CleanupTimeout == 0 {
		options.CleanupTimeout = 5 * time.Second
	}
	if options.CleanupTimeout < time.Millisecond || options.CleanupTimeout > 30*time.Second {
		return nil, public(contract.ErrInvalid)
	}
	profiles, err := roles.LoadProfiles()
	if err != nil {
		return nil, public(err)
	}
	return &RoleFactory{service: service, ports: ports, options: options, profiles: profiles}, nil
}

// DelegateRole is the single child entry point. A request observes persisted
// state; it never receives or competes for the SDK result channel.
func (f *RoleFactory) DelegateRole(ctx context.Context, req DelegateRoleRequest) (DelegationObservation, error) {
	if !validID(req.TaskID) || !validID(req.StepID) || req.PlanVersion < 1 {
		return DelegationObservation{}, public(contract.ErrInvalid)
	}
	v, err := f.service.Get(ctx, req.TaskID)
	if err != nil {
		return DelegationObservation{}, err
	}
	if d, ok := findDelegation(&v.Document, req.StepID); ok {
		if req.PlanVersion != d.PlanVersion && (req.PlanVersion != v.Document.Task.PlanVersion || !currentStep(&v.Document, req.StepID)) {
			return DelegationObservation{}, public(contract.ErrConflict)
		}
		if d.Status == "running" {
			run, err := f.reconcileOrphan(d, req)
			if err != nil {
				return DelegationObservation{}, err
			}
			return f.observe(ctx, req, run)
		}
		return f.observe(ctx, req)
	}
	if _, _, err = rolePreparation(v, req, f.service.epoch); err != nil {
		return DelegationObservation{}, public(err)
	}
	root, err := f.service.TaskContext(ctx, req.TaskID)
	if err != nil {
		return DelegationObservation{}, err
	}
	workCtx, finish, err := f.service.begin(root)
	if err != nil {
		return DelegationObservation{}, err
	}
	key := roleRunKey(req)
	f.service.mu.Lock()
	if existing, exists := f.service.roleRuns[key]; exists {
		f.service.mu.Unlock()
		finish()
		return f.observe(ctx, req, existing)
	}
	if len(f.service.roleRuns) >= 128 {
		f.service.mu.Unlock()
		finish()
		return DelegationObservation{}, public(contract.ErrLimit)
	}
	run := &roleRun{id: uuid.NewString(), done: make(chan struct{})}
	f.service.roleRuns[key] = run
	f.service.mu.Unlock()
	go func() {
		defer finish()
		defer func() {
			f.service.mu.Lock()
			close(run.done)
			delete(f.service.roleRuns, key)
			f.service.mu.Unlock()
		}()
		run.err = f.execute(workCtx, req, run)
	}()
	return f.observe(ctx, req, run)
}

// An accepted child with no live collector is uncertain, never permission to
// execute again. A later observer may reconcile it without any model calls.
func (f *RoleFactory) reconcileOrphan(d contract.Delegation, req DelegateRoleRequest) (*roleRun, error) {
	s := f.service
	_, finish, err := s.begin(s.root)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	key := roleRunKey(req)
	if existing := s.roleRuns[key]; existing != nil {
		s.mu.Unlock()
		finish()
		return existing, nil
	}
	if d.Execution == nil || d.Epoch != s.epoch || len(s.roleRuns) >= 128 {
		s.mu.Unlock()
		finish()
		return nil, public(contract.ErrConflict)
	}
	run := &roleRun{id: d.Execution.ClaimID, done: make(chan struct{}), reconciling: true}
	s.roleRuns[key] = run
	s.mu.Unlock()
	go func() {
		defer finish()
		defer func() { s.mu.Lock(); close(run.done); delete(s.roleRuns, key); s.mu.Unlock() }()
		lease := &controlLease{service: s}
		lease.active.Store(true)
		defer lease.active.Store(false)
		// Interruption and metadata cleanup do not grant permission to execute this input.
		binding := RoleBinding{TaskID: req.TaskID, DelegationID: d.ID, StepID: d.StepID, RoleID: d.Execution.RoleID, PlanVersion: d.PlanVersion}
		if input, err := roles.ParseInput(d.Execution.RoleID, d.Execution.Input); err == nil {
			binding.Input = *input
		}
		run.err = f.finishRole(lease, binding, d.Execution.ClaimID, contract.ErrInterrupted, nil)
	}()
	return run, nil
}

func roleRunKey(req DelegateRoleRequest) string { return req.TaskID + "/" + req.StepID }

func rolePreparation(view *contract.View, req DelegateRoleRequest, epoch string) (contract.Step, contract.Plan, error) {
	doc := &view.Document
	if view.StopRequested || doc.Task.State != contract.Running || doc.Task.Epoch != epoch || !doc.Task.DeadlineAt.After(time.Now()) {
		return contract.Step{}, contract.Plan{}, contract.ErrStopped
	}
	step, ok := doc.Steps[req.StepID]
	if !ok {
		return contract.Step{}, contract.Plan{}, contract.ErrNotFound
	}
	if req.PlanVersion != doc.Task.PlanVersion || !currentStep(doc, req.StepID) || stepContinued(doc, req.StepID) || step.Status != "pending" || hasUnknownWork(doc) {
		return contract.Step{}, contract.Plan{}, contract.ErrConflict
	}
	for _, dep := range step.DependsOn {
		if doc.Steps[dep].Status != "completed" {
			return contract.Step{}, contract.Plan{}, contract.ErrConflict
		}
	}
	for _, plan := range doc.Plans {
		if plan.Version == req.PlanVersion {
			return step, plan, nil
		}
	}
	return contract.Step{}, contract.Plan{}, contract.ErrInvalid
}

func (f *RoleFactory) execute(ctx context.Context, req DelegateRoleRequest, run *roleRun) (executionErr error) {
	s := f.service
	lease := &controlLease{service: s}
	lease.active.Store(true)
	defer lease.active.Store(false)
	var binding *RoleBinding
	var claim string
	var validated *contract.RoleResult
	// Adapter panics are failures, never successful SDK/FFUUZZ completions.
	defer func() {
		if recover() != nil {
			executionErr = contract.ErrRoleUnavailable
		}
		if executionErr == nil {
			executionErr = ctx.Err()
		}
		if binding != nil && claim != "" {
			if executionErr != nil {
				validated = nil
			}
			if err := f.finishRole(lease, *binding, claim, executionErr, validated); err != nil && executionErr == nil {
				executionErr = err
			}
		}
	}()
	v, err := s.Get(ctx, req.TaskID)
	if err != nil {
		return err
	}
	step, plan, err := rolePreparation(v, req, s.epoch)
	if err != nil {
		return err
	}
	profile, ok := f.profiles[step.Role]
	if !ok {
		return contract.ErrInvalid
	}
	prepared, err := f.ports.Prepare(ctx, RolePreparation{Task: v.Document.Task, Step: step, Plan: plan})
	if err != nil {
		return err
	}
	if plan.InputVersion == 1 {
		expected, resolveErr := s.ResolveStepInput(ctx, req.TaskID, req.PlanVersion, step.ID)
		if resolveErr != nil {
			return resolveErr
		}
		if !reflect.DeepEqual(prepared, expected) {
			return contract.ErrPermission
		}
	}
	input := roles.Input{SchemaVersion: 1, TaskID: req.TaskID, PlanVersion: req.PlanVersion, StepID: step.ID, RoleID: step.Role, Objective: step.Objective, TaskGoal: v.Document.Task.Goal, ConstraintsRef: plan.ConstraintsRef, Input: prepared}
	input.Continuation, err = continuationInput(&v.Document, step.ID)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(input)
	if err != nil {
		return contract.ErrInvalid
	}
	parsed, err := roles.ParseInput(step.Role, raw)
	if err != nil {
		return err
	}
	input = *parsed
	if err = f.checkSources(ctx, &v.Document, step, input); err != nil {
		return err
	}
	raw, err = json.Marshal(input)
	if err != nil {
		return contract.ErrInvalid
	}
	model, err := f.ports.Model(ctx, req.TaskID, f.options.ContextTokens)
	if err != nil {
		return err
	}
	contextTokens, err := roleModelContext(model, f.options.ContextTokens)
	if err != nil || model.Caller == nil || !bounded(model.ModelIdentity, 512) {
		return contract.ErrRoleUnavailable
	}
	sum := sha256.Sum256(raw)
	provenance := &contract.DelegationExecution{ClaimID: run.id, RoleID: step.Role, ProfileSHA256: profile.SHA256, InputSHA256: hex.EncodeToString(sum[:]), Input: raw, BackendID: v.Document.Task.BackendID, ModelIdentity: model.ModelIdentity}
	// Re-read revision before acceptance. SQL CAS/Stop/epoch checks remain the
	// final fence; no inference/tool execution has occurred during preparation.
	v, err = s.Get(ctx, req.TaskID)
	if err != nil {
		return err
	}
	_, acceptErr := s.AcceptDelegation(ctx, AcceptDelegationRequest{Command: Command{TaskID: req.TaskID, Key: "role-delegate:" + req.StepID, ExpectedRevision: v.Document.Task.Revision}, PlanVersion: req.PlanVersion, StepID: req.StepID, Execution: provenance})
	// A lost commit acknowledgement never justifies a new dispatcher nonce.
	// Only this original worker's exact persisted claim can authorize its run.
	confirmCtx, confirmCancel := context.WithTimeout(context.Background(), f.options.CleanupTimeout)
	defer confirmCancel()
	confirmCtx = context.WithValue(confirmCtx, controlLeaseKey{}, lease)
	v, err = s.Get(confirmCtx, req.TaskID)
	if err != nil {
		return errors.Join(acceptErr, err)
	}
	d, exists := findDelegation(&v.Document, req.StepID)
	if !exists {
		if acceptErr != nil {
			return acceptErr
		}
		return contract.ErrConflict
	}
	if d.Execution == nil || d.Execution.ClaimID != run.id || d.Epoch != s.epoch {
		return contract.ErrConflict
	}
	b := RoleBinding{TaskID: req.TaskID, DelegationID: d.ID, StepID: step.ID, RoleID: step.Role, PlanVersion: req.PlanVersion, Input: input}
	binding = &b
	claim = run.id
	if d.Status != "running" || v.StopRequested || ctx.Err() != nil {
		return contract.ErrStopped
	}
	boundTools, err := f.ports.Tools(ctx, cloneRoleBinding(b))
	if err != nil {
		return err
	}
	allowed := make([]tools.Tool, 0, len(boundTools))
	for _, tool := range boundTools {
		if tool == nil {
			return contract.ErrInvalid
		}
		if err = s.AuthorizeTool(ctx, req.TaskID, d.ID, tool.Name()); err != nil {
			if errors.Is(err, contract.ErrPermission) {
				continue
			}
			return err
		}
		allowed = append(allowed, tool)
	}
	candidate, err := roles.Run(ctx, roles.RunRequest{Profile: profile, Input: raw, Caller: model.Caller, ModelIdentity: model.ModelIdentity, ContextTokens: contextTokens, OutputTokens: model.OutputTokens, Tools: allowed, Authorize: func(callCtx context.Context, name string) error {
		return s.AuthorizeTool(callCtx, req.TaskID, d.ID, name)
	}, ValidateCandidate: func(callCtx context.Context, result *contract.RoleResult) error {
		return f.ports.ValidateResult(context.WithValue(callCtx, controlLeaseKey{}, lease), cloneRoleBinding(b), result)
	}})
	if err != nil {
		if errors.Is(err, roles.ErrCandidateValidation) {
			return errors.Join(contract.ErrRoleResult, err)
		}
		return err
	}
	// roles.Run returns a freshly ParseResult-validated candidate. Recheck live
	// references below; the verifier receives a deep copy, not this candidate.
	if step.Role == "fuzzer" {
		data, _ := roles.DecodeData(step.Role, candidate.Data)
		fuzzer := data.(*roles.FuzzerData)
		if fuzzer.CompletionCondition != input.Input.CompletionCondition {
			return contract.ErrRoleResult
		}
	}
	if err = f.ports.ValidateResult(ctx, cloneRoleBinding(b), cloneRoleResult(candidate)); err != nil {
		return errors.Join(contract.ErrRoleResult, err)
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if err = f.checkResult(ctx, b, candidate); err != nil {
		return err
	}
	validated = candidate
	return nil
}

func (f *RoleFactory) checkResult(ctx context.Context, binding RoleBinding, result *contract.RoleResult) error {
	if binding.RoleID != "fuzzer" {
		return nil
	}
	data, err := roles.DecodeData(binding.RoleID, result.Data)
	if err != nil {
		return contract.ErrRoleResult
	}
	fuzzer := data.(*roles.FuzzerData)
	if result.Outcome == "ready" && (len(fuzzer.CampaignRefs) != 1 || len(fuzzer.RunRefs) != 1) {
		return contract.ErrRoleResult
	}
	v, err := f.service.Get(ctx, binding.TaskID)
	if err != nil {
		return err
	}
	if result.Outcome == "ready" && fuzzer.CompletionCondition == "run_started" && !f.service.fuzzerStartedReady(&v.Document, binding.StepID, result) {
		return contract.ErrRoleResult
	}
	owned := func(kind, id string) bool {
		for _, resource := range v.Document.Resources {
			if resource.Kind == kind && (resource.ResourceID == id || kind == "run" && resource.RunID == id) && v.Document.Actions[resource.ActionID].StepID == binding.StepID {
				return true
			}
		}
		return false
	}
	for kind, refs := range map[string][]string{"operation": fuzzer.OperationRefs, "campaign": fuzzer.CampaignRefs, "run": fuzzer.RunRefs} {
		for _, id := range refs {
			if !owned(kind, id) {
				return contract.ErrRoleResult
			}
		}
	}
	return nil
}

func (f *RoleFactory) checkSources(ctx context.Context, doc *contract.Document, step contract.Step, input roles.Input) error {
	for _, source := range input.Input.Sources {
		if source.Kind == "snapshot" {
			snapshot, err := f.service.GetSnapshot(ctx, doc.Task.ID, source.ID)
			if err != nil {
				return err
			}
			kind := "input"
			if step.Role == "reporter" {
				kind = "report"
			}
			if !snapshot.Available || snapshot.Kind != kind || !snapshot.ExpiresAt.After(time.Now()) {
				return contract.ErrPermission
			}
			continue
		}
		d, exists := doc.Delegations[source.ID]
		if !exists || d.Result == nil || d.Status != "completed" && d.Status != "partial" {
			return contract.ErrPermission
		}
		found := false
		for _, dep := range step.DependsOn {
			if dep == d.StepID {
				found = true
			}
		}
		if !found {
			return contract.ErrPermission
		}
	}
	return nil
}

func cloneRoleBinding(value RoleBinding) RoleBinding {
	value.Input.Input.Sources = append([]roles.Source{}, value.Input.Input.Sources...)
	if value.Input.Continuation != nil {
		copy := *value.Input.Continuation
		copy.Clarifications = append([]roles.Clarification{}, copy.Clarifications...)
		value.Input.Continuation = &copy
	}
	return value
}

func cloneRoleResult(value *contract.RoleResult) *contract.RoleResult {
	copy := *value
	copy.Data = append(json.RawMessage{}, value.Data...)
	copy.Limitations = append([]string{}, value.Limitations...)
	copy.Questions = append([]string{}, value.Questions...)
	return &copy
}

func findDelegation(doc *contract.Document, step string) (contract.Delegation, bool) {
	for _, d := range doc.Delegations {
		if d.StepID == step {
			return d, true
		}
	}
	return contract.Delegation{}, false
}

func (f *RoleFactory) observe(ctx context.Context, req DelegateRoleRequest, known ...*roleRun) (DelegationObservation, error) {
	reconciled := false
	for {
		v, err := f.service.Get(ctx, req.TaskID)
		if err != nil {
			return DelegationObservation{}, err
		}
		d, exists := findDelegation(&v.Document, req.StepID)
		if exists && d.Status != "running" {
			return roleObservation(&v.Document, d), nil
		}
		f.service.mu.Lock()
		run := f.service.roleRuns[roleRunKey(req)]
		f.service.mu.Unlock()
		if len(known) > 0 {
			run = known[0]
		}
		if run == nil {
			return DelegationObservation{}, public(contract.ErrConflict)
		}
		if run.reconciling {
			reconciled = true
		}
		select {
		case <-ctx.Done():
			return DelegationObservation{}, public(ctx.Err())
		case <-run.done:
			v, err = f.service.Get(ctx, req.TaskID)
			if err != nil {
				return DelegationObservation{}, err
			}
			if d, exists = findDelegation(&v.Document, req.StepID); exists && d.Status != "running" {
				return roleObservation(&v.Document, d), nil
			}
			if exists && d.Status == "running" && !reconciled {
				reconciled = true
				next, err := f.reconcileOrphan(d, req)
				if err != nil {
					return DelegationObservation{}, err
				}
				known = []*roleRun{next}
				continue
			}
			if run.err != nil {
				return DelegationObservation{}, public(run.err)
			}
			return DelegationObservation{}, public(contract.ErrConflict)
		}
	}
}

func roleObservation(doc *contract.Document, d contract.Delegation) DelegationObservation {
	observation := DelegationObservation{DelegationID: d.ID, StepID: d.StepID, RoleID: doc.Steps[d.StepID].Role, Status: d.Status, Summary: "Role execution ended", Limitations: []string{}, Error: d.Failure, CleanupPending: d.CleanupPending}
	if d.Result != nil {
		ref := d.ID
		observation.ResultRef = &ref
		observation.Summary = d.Result.Summary
		observation.Limitations = append([]string{}, d.Result.Limitations...)
	}
	return observation
}
