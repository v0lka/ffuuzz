package autopilot

import (
	"context"
	"errors"
	"strconv"
	"time"

	"ffuuzz/internal/autopilot/contract"
	plannersdk "ffuuzz/internal/autopilot/planner"
	"github.com/google/uuid"
)

type PlannerModelFactory func(context.Context, string, int) (RoleModel, error)
type PlannerOptions struct {
	ContextTokens, MaxSteps int
	DrainTimeout            time.Duration
}
type Planner struct {
	service *TaskService
	roles   *RoleFactory
	model   PlannerModelFactory
	options PlannerOptions
}
type PlannerRequest struct {
	TaskID, Key  string
	PlanningOnly bool
	// Only Workspace execution requests bind completion to its initial progress.
	workspaceExecution bool
	workspaceSequence  int64
	// Only the workspace report handoff sets these immutable, host-only values.
	reportingStepID, reportingSourceID string
	reportingPlanVersion               int64
}
type PlannerObservation struct {
	TurnID  string                `json:"turn_id"`
	Status  string                `json:"status"`
	Reply   string                `json:"reply"`
	Failure *contract.RoleFailure `json:"error"`
}
type plannerRun struct {
	claim, keyHash string
	done           chan struct{}
	accepted       chan struct{}
	acceptance     PlannerObservation
	acceptErr      error
	err            error
	reconciling    bool
}

func NewPlanner(service *TaskService, factory *RoleFactory, model PlannerModelFactory, options PlannerOptions) (*Planner, error) {
	if service == nil || factory == nil || factory.service != service || model == nil || options.ContextTokens <= 0 || options.ContextTokens > 2_000_000 {
		return nil, public(contract.ErrInvalid)
	}
	if options.MaxSteps == 0 {
		options.MaxSteps = 12
	}
	if options.DrainTimeout == 0 {
		options.DrainTimeout = 5 * time.Second
	}
	if options.MaxSteps < 1 || options.MaxSteps > 12 || options.DrainTimeout < time.Millisecond || options.DrainTimeout > 30*time.Second {
		return nil, public(contract.ErrInvalid)
	}
	return &Planner{service: service, roles: factory, model: model, options: options}, nil
}

func plannerKey(req PlannerRequest) string {
	if req.reportingStepID != "" || req.reportingSourceID != "" || req.reportingPlanVersion != 0 {
		intent := struct {
			Key, Step, Source string
			PlanVersion       int64
		}{req.Key, req.reportingStepID, req.reportingSourceID, req.reportingPlanVersion}
		return "planner-report:" + identity(req.TaskID, req.Key, "reporting", intent).Fingerprint
	}
	return "planner-turn:" + req.Key
}
func plannerHash(req PlannerRequest) string {
	return identity(req.TaskID, plannerKey(req), "planner_started", struct{}{}).KeyHash
}
func findPlannerTurn(doc *contract.Document, keyHash string) (contract.PlannerTurn, bool) {
	for _, turn := range doc.PlannerTurns {
		if turn.KeyHash == keyHash {
			return turn, true
		}
	}
	return contract.PlannerTurn{}, false
}

// Submit returns after the interaction has a durable, exact dispatch claim.
// Model work belongs to TaskService even if this observing request disappears.
func (p *Planner) Submit(ctx context.Context, req PlannerRequest) (PlannerObservation, error) {
	observation, _, err := p.submit(ctx, req)
	return observation, err
}

// Run accepts one interaction and observes its completion. Duplicate observers
// never restart model work; only Stop/deadline cancels an accepted interaction.
func (p *Planner) Run(ctx context.Context, req PlannerRequest) (PlannerObservation, error) {
	observation, run, err := p.submit(ctx, req)
	if err != nil || run == nil {
		return observation, err
	}
	return p.observe(ctx, req, run)
}

func (p *Planner) submit(ctx context.Context, req PlannerRequest) (PlannerObservation, *plannerRun, error) {
	if !validID(req.TaskID) || !validKey(req.Key) || len(plannerKey(req)) > 128 {
		return PlannerObservation{}, nil, public(contract.ErrInvalid)
	}
	v, err := p.service.Get(ctx, req.TaskID)
	if err != nil {
		return PlannerObservation{}, nil, err
	}
	if turn, ok := findPlannerTurn(&v.Document, plannerHash(req)); ok {
		if turn.Status != "running" {
			return plannerObservation(turn), nil, nil
		}
		run, err := p.reconcileTurn(req, turn)
		if err != nil {
			return PlannerObservation{}, nil, err
		}
		return p.accepted(ctx, run)
	}
	if req.PlanningOnly && !v.Document.Task.StartedAt.IsZero() {
		return PlannerObservation{}, nil, public(contract.ErrConflict)
	}
	if v.Document.Task.State == contract.WaitingUser || unansweredQuestions(&v.Document) > 0 {
		return PlannerObservation{}, nil, public(plannersdk.ErrWaitingUser)
	}
	root, err := p.service.TaskContext(ctx, req.TaskID)
	if err != nil {
		return PlannerObservation{}, nil, err
	}
	work, finish, err := p.service.begin(root)
	if err != nil {
		return PlannerObservation{}, nil, err
	}
	s := p.service
	s.mu.Lock()
	if existing := s.plannerRuns[req.TaskID]; existing != nil {
		s.mu.Unlock()
		finish()
		if existing.keyHash != plannerHash(req) {
			return PlannerObservation{}, nil, public(contract.ErrConflict)
		}
		return p.accepted(ctx, existing)
	}
	if len(s.plannerRuns) >= 128 {
		s.mu.Unlock()
		finish()
		return PlannerObservation{}, nil, public(contract.ErrLimit)
	}
	run := &plannerRun{claim: uuid.NewString(), keyHash: plannerHash(req), done: make(chan struct{}), accepted: make(chan struct{})}
	s.plannerRuns[req.TaskID] = run
	s.mu.Unlock()
	go func() {
		defer finish()
		defer func() { s.mu.Lock(); close(run.done); delete(s.plannerRuns, req.TaskID); s.mu.Unlock() }()
		run.err = p.execute(work, req, run)
	}()
	return p.accepted(ctx, run)
}

func (p *Planner) accepted(ctx context.Context, run *plannerRun) (PlannerObservation, *plannerRun, error) {
	select {
	case <-ctx.Done():
		return PlannerObservation{}, nil, public(ctx.Err())
	case <-run.accepted:
		return run.acceptance, run, public(run.acceptErr)
	}
}

func (p *Planner) execute(ctx context.Context, req PlannerRequest, run *plannerRun) (runErr error) {
	lease := &controlLease{service: p.service}
	lease.active.Store(true)
	defer lease.active.Store(false)
	turnID, answer := "", ""
	var prepared *plannerPreparedPlan
	accepted := false
	defer func() {
		if recover() != nil {
			runErr = contract.ErrRoleUnavailable
		}
		if runErr == nil {
			runErr = ctx.Err()
		}
		if turnID != "" {
			if err := p.finish(lease, req.TaskID, turnID, run.claim, answer, runErr, prepared); err != nil && runErr == nil {
				runErr = err
			}
		}
		if !accepted {
			run.acceptErr = runErr
			close(run.accepted)
		}
	}()
	_, acceptErr := p.service.plannerCommand(ctx, req.TaskID, plannerKey(req), func(cmd Command) (contract.Receipt, error) {
		return p.service.beginPlannerTurn(ctx, plannerTurnRequest{Command: cmd, ClaimID: run.claim, PlanningOnly: req.PlanningOnly, workspaceExecution: req.workspaceExecution, workspaceSequence: req.workspaceSequence})
	})
	confirm, cancel := context.WithTimeout(context.Background(), p.options.DrainTimeout)
	defer cancel()
	confirm = context.WithValue(confirm, controlLeaseKey{}, lease)
	v, err := p.service.Get(confirm, req.TaskID)
	if err != nil {
		return errors.Join(acceptErr, err)
	}
	turn, exists := findPlannerTurn(&v.Document, run.keyHash)
	if !exists {
		if acceptErr != nil {
			return acceptErr
		}
		return contract.ErrConflict
	}
	if turn.ClaimID != run.claim || turn.Epoch != p.service.epoch {
		return contract.ErrConflict
	}
	turnID = turn.ID
	run.acceptance = plannerObservation(turn)
	accepted = true
	close(run.accepted)
	if turn.Status != "running" || v.StopRequested || ctx.Err() != nil {
		return contract.ErrStopped
	}
	reporting, err := p.bindReporting(ctx, req, v)
	if err != nil {
		return err
	}
	model, err := p.model(ctx, req.TaskID, p.options.ContextTokens)
	if err != nil {
		return err
	}
	contextTokens, err := roleModelContext(model, p.options.ContextTokens)
	if err != nil {
		return err
	}
	// One current authoritative read fixes both the initial context and the
	// advertised phase capabilities. Decision boundaries still refresh state.
	v, err = p.service.Get(ctx, req.TaskID)
	if err != nil {
		return err
	}
	if err := reporting.check(ctx, p.service, v); err != nil {
		return err
	}
	initial, err := plannerInitialContext(v, reporting)
	if err != nil {
		return err
	}
	index := 0
	binding := bindPlannerTools(v)
	mode := plannersdk.ModeExecution
	if reporting.stepID != "" {
		mode = plannersdk.ModeReporting
	}
	var preparation *plannerPreparation
	var planPrepared func(context.Context) (bool, error)
	var finishAllowed func(context.Context) (bool, error)
	if reporting.stepID != "" {
		finishAllowed = func(call context.Context) (bool, error) { return reporting.finishAllowed(call, p.service, req.TaskID) }
	}
	if v.Document.Task.StartedAt.IsZero() {
		mode = plannersdk.ModePlanning
		preparation = &plannerPreparation{service: p.service, work: ctx, taskID: req.TaskID, turnID: turnID, claim: run.claim, goalVersion: v.Document.Task.GoalVersion}
		planPrepared = preparation.ready
	}
	result, err := plannersdk.RunInteraction(ctx, plannersdk.RunRequest{Caller: model.Caller, ModelIdentity: model.ModelIdentity, ContextTokens: contextTokens, OutputTokens: model.OutputTokens, MaxSteps: p.options.MaxSteps, Mode: mode, Input: initial, Tools: p.phaseToolsPrepared(req.TaskID, turnID, run.claim, v, preparation, reporting), PlanPrepared: planPrepared, FinishAllowed: finishAllowed, Authorize: func(call context.Context, name string) error { return p.authorize(call, req.TaskID, name) }, Boundary: func(call context.Context) (string, func() error, error) {
		index++
		return p.boundary(call, req.TaskID, turnID, run.claim, index, v.Document.Task.GoalVersion, binding, reporting)
	}})
	answer = result.Answer
	if err == nil && result.Outcome == plannersdk.OutcomePlanPrepared && preparation != nil {
		prepared = preparation.proof
	}
	return err
}

func (p *Planner) boundary(ctx context.Context, taskID, turnID, claim string, index int, initialGoalVersion int64, binding plannerToolBinding, reporting ...plannerReportingBinding) (string, func() error, error) {
	v, err := p.service.Get(ctx, taskID)
	if err != nil {
		return "", nil, err
	}
	if v.StopRequested {
		return "", nil, contract.ErrStopped
	}
	// The original goal is retained in this interaction's context. A trusted
	// revision starts a fresh interaction instead of accepting a stale goal.
	if v.Document.Task.GoalVersion != initialGoalVersion || !binding.matches(v) {
		return "", nil, contract.ErrConflict
	}
	if v.Document.Task.State == contract.WaitingUser || unansweredQuestions(&v.Document) > 0 {
		return "", nil, plannersdk.ErrWaitingUser
	}
	if len(reporting) > 0 {
		if err := reporting[0].check(ctx, p.service, v); err != nil {
			return "", nil, err
		}
	}
	key := "planner-decision:" + turnID + ":" + strconv.Itoa(index)
	r, err := p.service.plannerCommand(ctx, taskID, key, func(cmd Command) (contract.Receipt, error) {
		request := plannerDecisionRequest{Command: cmd, TurnID: turnID, ClaimID: claim, Index: index}
		if len(reporting) > 0 {
			request.reportingStepID = reporting[0].stepID
		}
		return p.service.openPlannerDecision(ctx, request)
	})
	if err != nil {
		return "", nil, err
	}
	v, err = p.service.Get(ctx, taskID)
	if err != nil {
		return "", nil, err
	}
	if v.StopRequested || v.Document.Task.State == contract.Stopping || v.Document.Task.State.Terminal() {
		return "", nil, contract.ErrStopped
	}
	if v.Document.Task.State == contract.WaitingUser || unansweredQuestions(&v.Document) > 0 {
		return "", nil, plannersdk.ErrWaitingUser
	}
	if !binding.matches(v) {
		return "", nil, contract.ErrConflict
	}
	if len(reporting) > 0 {
		if err := reporting[0].check(ctx, p.service, v); err != nil {
			return "", nil, err
		}
	}
	turn, ok := v.Document.PlannerTurns[turnID]
	if !ok {
		return "", nil, contract.ErrNotFound
	}
	var decision contract.PlannerDecision
	for _, candidate := range turn.Decisions {
		if candidate.ID == r.EntityID {
			decision = candidate
		}
	}
	if decision.ID == "" {
		return "", nil, contract.ErrConflict
	}
	if decision.GoalVersion != initialGoalVersion || decision.GoalVersion != v.Document.Task.GoalVersion ||
		decision.PlanVersion != v.Document.Task.PlanVersion || decision.SelectionHash != plannerSelectionHash(v.Document.Task) {
		return "", nil, contract.ErrConflict
	}
	messages := []contract.Message{}
	for _, id := range decision.MessageIDs {
		for _, m := range v.Document.Messages {
			if m.ID == id {
				messages = append(messages, m)
			}
		}
	}
	raw, err := plannerBoundaryContext(v, decision.GoalVersion, decision.PlanVersion, messages, reporting...)
	if err != nil {
		return "", nil, contract.ErrLimit
	}
	ack := func() error {
		_, err := p.service.plannerCommand(ctx, taskID, "planner-ack:"+decision.ID, func(cmd Command) (contract.Receipt, error) {
			return p.service.acknowledgePlannerMessages(ctx, plannerAckRequest{Command: cmd, TurnID: turnID, ClaimID: claim, DecisionID: decision.ID})
		})
		return err
	}
	return raw, ack, nil
}

func plannerBoundaryContext(v *contract.View, goalVersion, planVersion int64, messages []contract.Message, reporting ...plannerReportingBinding) (string, error) {
	execution := projectPlannerExecution(v)
	projection := struct {
		plannerPhaseProjection
		GoalVersion            int64                    `json:"goal_version"`
		State                  contract.State           `json:"state"`
		PlanVersion            int64                    `json:"plan_version"`
		Messages               []contract.Message       `json:"user_messages"`
		ConstraintsRef         string                   `json:"constraints_ref"`
		InputRefs              []string                 `json:"input_refs"`
		ApprovedConstraintsRef string                   `json:"approved_constraints_ref"`
		Limits                 contract.Limits          `json:"limits"`
		ExecutionContext       *plannerExecutionContext `json:"execution_context,omitempty"`
		NewStepIDs             []string                 `json:"new_step_ids"`
		ReportingStepID        string                   `json:"reporting_step_id,omitempty"`
		ReportingFinishAllowed *bool                    `json:"reporting_finish_allowed,omitempty"`
		PlanningMode           string                   `json:"planning_mode"`
		AllowedNewRoles        []string                 `json:"allowed_new_roles"`
	}{projectPlannerPhase(v), goalVersion, v.Document.Task.State, planVersion, messages, v.Document.Task.ConstraintsRef, v.Document.Task.InputRefs, v.Document.Task.ApprovedConstraintsRef, v.Document.Task.Limits, execution, bindPlannerSteps(v).NewIDs, "", nil, plannerModeName(v.Document.Task.PlanningMode), plannerAllowedNewRoles(v.Document.Task.PlanningMode)}
	if len(reporting) > 0 {
		projection.ReportingStepID = reporting[0].stepID
		if reporting[0].stepID != "" {
			allowed := reporting[0].settled(&v.Document)
			projection.ReportingFinishAllowed = &allowed
		}
	}
	return plannerExecutionOutput(projection, execution)
}

func (p *Planner) finish(lease *controlLease, taskID, turnID, claim, answer string, runErr error, prepared ...*plannerPreparedPlan) error {
	ctx, cancel := context.WithTimeout(context.Background(), p.options.DrainTimeout)
	defer cancel()
	ctx = context.WithValue(ctx, controlLeaseKey{}, lease)
	v, err := p.service.Get(ctx, taskID)
	if err != nil {
		return err
	}
	turn := v.Document.PlannerTurns[turnID]
	if turn.Status != "running" {
		return nil
	}
	status := "completed"
	var failure *contract.RoleFailure
	if errors.Is(runErr, plannersdk.ErrWaitingUser) || v.Document.Task.State == contract.WaitingUser && unansweredQuestions(&v.Document) > 0 {
		status = "waiting_user"
		answer = "Waiting for your answer"
		for i := len(v.Document.Messages) - 1; i >= 0; i-- {
			if m := v.Document.Messages[i]; m.Kind == "question" {
				answer = m.Text
				break
			}
		}
	} else if runErr != nil {
		status = "failed"
		answer = ""
		failure = roleFailure(runErr, status)
		if errors.Is(runErr, contract.ErrReportingPending) {
			failure = &contract.RoleFailure{Code: "REPORTING_INCOMPLETE", Message: "The assigned Reporter interaction has not completed"}
		}
	}
	if v.StopRequested || errors.Is(runErr, context.Canceled) || errors.Is(runErr, context.DeadlineExceeded) || errors.Is(runErr, contract.ErrStopped) || errors.Is(runErr, contract.ErrInterrupted) || errors.Is(runErr, contract.ErrOwnership) {
		status = "interrupted"
		answer = ""
		failure = roleFailure(runErr, status)
	}
	_, err = p.service.plannerCommand(ctx, taskID, "planner-finish:"+turnID, func(cmd Command) (contract.Receipt, error) {
		req := plannerFinishRequest{Command: cmd, TurnID: turnID, ClaimID: claim, Status: status, Reply: answer, Failure: failure}
		if runErr == nil && len(prepared) == 1 {
			req.Prepared = prepared[0]
		}
		return p.service.completePlannerTurn(ctx, req)
	})
	return err
}

func (p *Planner) reconcileTurn(req PlannerRequest, turn contract.PlannerTurn) (*plannerRun, error) {
	s := p.service
	_, finish, err := s.begin(s.root)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	if active := s.plannerRuns[req.TaskID]; active != nil {
		s.mu.Unlock()
		finish()
		if active.keyHash != turn.KeyHash {
			return nil, public(contract.ErrConflict)
		}
		return active, nil
	}
	if turn.Epoch != s.epoch || len(s.plannerRuns) >= 128 {
		s.mu.Unlock()
		finish()
		return nil, public(contract.ErrConflict)
	}
	run := &plannerRun{claim: turn.ClaimID, keyHash: turn.KeyHash, done: make(chan struct{}), accepted: make(chan struct{}), acceptance: plannerObservation(turn), reconciling: true}
	close(run.accepted)
	s.plannerRuns[req.TaskID] = run
	s.mu.Unlock()
	go func() {
		defer finish()
		defer func() { s.mu.Lock(); close(run.done); delete(s.plannerRuns, req.TaskID); s.mu.Unlock() }()
		lease := &controlLease{service: s}
		lease.active.Store(true)
		defer lease.active.Store(false)
		run.err = p.finish(lease, req.TaskID, turn.ID, turn.ClaimID, "", contract.ErrInterrupted)
	}()
	return run, nil
}

func (p *Planner) observe(ctx context.Context, req PlannerRequest, run *plannerRun) (PlannerObservation, error) {
	reconciled := run.reconciling
	for {
		v, err := p.service.Get(ctx, req.TaskID)
		if err != nil {
			return PlannerObservation{}, err
		}
		if turn, ok := findPlannerTurn(&v.Document, run.keyHash); ok && turn.Status != "running" {
			return plannerObservation(turn), nil
		}
		select {
		case <-ctx.Done():
			return PlannerObservation{}, public(ctx.Err())
		case <-run.done:
			v, err = p.service.Get(ctx, req.TaskID)
			if err != nil {
				return PlannerObservation{}, err
			}
			turn, ok := findPlannerTurn(&v.Document, run.keyHash)
			if ok && turn.Status != "running" {
				return plannerObservation(turn), nil
			}
			if ok && !reconciled {
				reconciled = true
				next, err := p.reconcileTurn(req, turn)
				if err != nil {
					return PlannerObservation{}, err
				}
				run = next
				continue
			}
			if run.err != nil {
				return PlannerObservation{}, public(run.err)
			}
			return PlannerObservation{}, public(contract.ErrConflict)
		}
	}
}
func plannerObservation(turn contract.PlannerTurn) PlannerObservation {
	return PlannerObservation{TurnID: turn.ID, Status: turn.Status, Reply: turn.Reply, Failure: turn.Failure}
}
