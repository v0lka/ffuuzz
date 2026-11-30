package autopilot

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	spark "github.com/v0lka/sp4rk/llm"
	"github.com/v0lka/sp4rk/tools"

	"ffuuzz/internal/autopilot/contract"
	plannersdk "ffuuzz/internal/autopilot/planner"
	"ffuuzz/internal/autopilot/recon"
	"ffuuzz/internal/autopilot/roles"
)

func plannerResponse(t *testing.T, name string, input any) *spark.ChatResponse {
	t.Helper()
	return &spark.ChatResponse{Model: "fixture", StopReason: "tool_use", Message: spark.Message{Role: "assistant", ToolCalls: []spark.ToolCall{{ID: uuid.NewString(), Name: name, Input: factoryJSON(t, input)}}}}
}

func plannerFinish(t *testing.T, answer string) *spark.ChatResponse {
	t.Helper()
	return plannerResponse(t, "finish", map[string]string{"answer": answer})
}

func plannerPlanArguments(f fixture) map[string]any {
	steps := make([]map[string]any, 0, len(f.steps))
	for _, step := range f.steps {
		steps = append(steps, map[string]any{"id": step.ID, "role": step.Role, "objective": step.Objective, "input": step.Input, "depends_on": step.DependsOn, "required": step.Required})
	}
	return map[string]any{"version": 1, "constraints_ref": f.constraints, "steps": steps}
}

// A legitimate scripted replan preserves accepted obligations and adds a
// distinct saved-input analysis step, rather than republishing the same plan.
func plannerAdditionalWorkArguments(f fixture) map[string]any {
	args := plannerPlanArguments(f)
	args["version"] = 2
	step := f.steps[0]
	step.ID = plannerStepID(f.id, len(f.steps))
	step.Objective = "Inspect response-status coverage gaps in the selected saved inputs"
	step.DependsOn = []string{f.steps[0].ID}
	steps := args["steps"].([]map[string]any)
	args["steps"] = append(steps, map[string]any{"id": step.ID, "role": step.Role, "objective": step.Objective, "input": step.Input, "depends_on": step.DependsOn, "required": step.Required})
	return args
}

func plannerRuntimeFixture(t *testing.T, caller factoryCaller) (fixture, *Planner, *atomic.Int32, string) {
	t.Helper()
	f := foundation(t, false, 1)
	for slot := range f.steps {
		f.steps[slot].ID = plannerStepID(f.id, slot)
	}
	f.constraints = addPolicy(t, f, strings.Replace(fixturePolicy, `"tools":{"recon":["inspect_inputs"]}`, `"tools":{"planner":["get_task_context","inspect_inputs","ask_user","propose_plan","delegate_role","get_step_result","request_task_stop"],"recon":["inspect_inputs","get_endpoint_tree"]}`, 1))
	recording, operation, exchange, snapshot := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	manifest := recon.Manifest{SchemaVersion: 1, TaskID: f.id, ConstraintsRef: f.constraints,
		Recordings: []recon.Recording{{ID: recording, Kind: "independent", EntryCount: 1, SelectedCount: 1, Complete: true}},
		Operations: []recon.Operation{{ID: operation, Origin: "http://fixture.test:80", Method: "GET", Path: "/[segment]", ExchangeRefs: []string{exchange}, Usable: true}},
		Exchanges:  []recon.Exchange{{ID: exchange, RecordingID: recording, OperationID: operation, Sequence: 0, Status: 200, InScope: true}}, Gaps: []recon.Gap{}}
	if err := f.service.PutSnapshot(context.Background(), contract.Snapshot{ID: snapshot, TaskID: f.id, Kind: "input", Content: factoryJSON(t, manifest), ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.SelectInputs(context.Background(), SelectInputsRequest{Command: f.cmd("select-runtime-input"), InputRefs: []string{snapshot}, ConstraintsRef: f.constraints}); err != nil {
		t.Fatal(err)
	}
	f.steps[0].Input = factoryJSON(t, PlanStepInput{InputSources: []InputBinding{{Kind: "snapshot", ID: snapshot}}})
	host, err := recon.New(f.service)
	if err != nil {
		t.Fatal(err)
	}
	result := contract.RoleResult{SchemaVersion: 1, Outcome: "ready", Summary: "Selected immutable operation inspected", Data: factoryJSON(t, roles.ReconData{OperationRefs: []string{operation}, ExchangeRefs: []string{exchange}, SetupDependencies: []roles.SetupDependency{}, Coverage: roles.Coverage{UsableOperationRefs: []string{operation}, MissingInputs: []string{}}}), Limitations: []string{}, Questions: []string{}}
	roleCalls := &atomic.Int32{}
	ports := RolePorts{
		Prepare: func(ctx context.Context, req RolePreparation) (roles.RoleInput, error) {
			return f.service.ResolveStepInput(ctx, req.Task.ID, req.Plan.Version, req.Step.ID)
		},
		Model: func(context.Context, string, int) (RoleModel, error) {
			return RoleModel{ModelIdentity: "openai/fixture", OutputTokens: 1024, Caller: factoryCaller(func(_ context.Context, request spark.ChatRequest) (*spark.ChatResponse, error) {
				if roleCalls.Add(1) == 1 {
					arguments := map[string]any{"offset": 0, "limit": 16}
					for _, tool := range request.Tools {
						if tool.Name != "inspect_inputs" {
							continue
						}
						var schema struct {
							Properties map[string]json.RawMessage `json:"properties"`
						}
						if json.Unmarshal(tool.InputSchema, &schema) != nil {
							return nil, errors.New("Recon fixture did not receive its actual reader schema")
						}
						if _, required := schema.Properties["snapshot_id"]; required {
							arguments["snapshot_id"] = snapshot
						}
					}
					return plannerResponse(t, "inspect_inputs", arguments), nil
				}
				found := false
				for _, message := range request.Messages {
					found = found || strings.Contains(message.Content, exchange)
				}
				if !found {
					return nil, errors.New("Recon did not receive its scoped immutable input page")
				}
				return factoryFinish(t, result), nil
			})}, nil
		},
		Tools: func(ctx context.Context, binding RoleBinding) ([]tools.Tool, error) {
			return host.Tools(ctx, binding.TaskID, binding.Input.Input)
		},
		ValidateResult: func(ctx context.Context, binding RoleBinding, result *contract.RoleResult) error {
			return host.ValidateResult(ctx, binding.TaskID, binding.Input.Input, result)
		},
		Cleanup: func(context.Context, RoleBinding) error { return nil },
	}
	factory, err := NewRoleFactory(f.service, ports, RoleFactoryOptions{ContextTokens: 32768, CleanupTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	planner, err := NewPlanner(f.service, factory, func(context.Context, string, int) (RoleModel, error) {
		return RoleModel{Caller: caller, ModelIdentity: "openai/fixture", OutputTokens: 1024}, nil
	}, PlannerOptions{ContextTokens: 32768, DrainTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	return f, planner, roleCalls, snapshot
}

func TestPlannerRuntimePlansBeforeStartAndDelegatesRealReconAfterStart(t *testing.T) {
	var f fixture
	var calls atomic.Int32
	caller := factoryCaller(func(_ context.Context, request spark.ChatRequest) (*spark.ChatResponse, error) {
		switch calls.Add(1) {
		case 1:
			return plannerResponse(t, "propose_plan", plannerPlanArguments(f)), nil
		case 2:
			return plannerResponse(t, "delegate_role", map[string]any{"plan_version": 1, "step_id": f.steps[0].ID}), nil
		case 3:
			found := false
			for _, message := range request.Messages {
				found = found || strings.Contains(message.Content, `"status":"completed"`)
			}
			if !found {
				return nil, errors.New("Planner did not receive the committed Recon observation")
			}
			return plannerResponse(t, "get_step_result", map[string]string{"step_id": f.steps[0].ID}), nil
		default:
			return plannerFinish(t, "Recon is committed. The remaining goal still requires later roles and a report."), nil
		}
	})
	var p *Planner
	var roleCalls *atomic.Int32
	f, p, roleCalls, _ = plannerRuntimeFixture(t, caller)
	first, err := p.Run(context.Background(), PlannerRequest{TaskID: f.id, Key: "prepare"})
	if err != nil || first.Status != "completed" || calls.Load() != 1 || roleCalls.Load() != 0 {
		t.Fatal(first, err, calls.Load(), roleCalls.Load())
	}
	view, _ := f.service.Get(context.Background(), f.id)
	if view.Document.Task.State != contract.Ready || !view.Document.Task.StartedAt.IsZero() || len(view.Document.Delegations) != 0 {
		t.Fatal("preparation launched work", view.Document.Task)
	}
	if _, err := f.service.Start(context.Background(), StartRequest{Command: f.cmd("user-start"), PlanVersion: 1, ConstraintsRef: f.constraints}); err != nil {
		t.Fatal(err)
	}
	second, err := p.Run(context.Background(), PlannerRequest{TaskID: f.id, Key: "execute"})
	if err != nil || second.Status != "completed" || calls.Load() != 4 || roleCalls.Load() != 2 {
		t.Fatal(second, err, calls.Load(), roleCalls.Load())
	}
	view, _ = f.service.Get(context.Background(), f.id)
	d, exists := findDelegation(&view.Document, f.steps[0].ID)
	if !exists || d.Status != "completed" || d.Result == nil || view.Document.Task.State != contract.Running || view.Document.Task.ReportRef != "" {
		t.Fatal("interaction completion completed the whole task", view.Document)
	}
	if repeat, err := p.Run(context.Background(), PlannerRequest{TaskID: f.id, Key: "execute"}); err != nil || repeat != second || calls.Load() != 4 || roleCalls.Load() != 2 {
		t.Fatal("repeated observation restarted work", repeat, err)
	}
}

func TestPlannerRuntimeQuestionStopsBeforeAnotherModelCall(t *testing.T) {
	var calls atomic.Int32
	f, p, _, _ := plannerRuntimeFixture(t, factoryCaller(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
		calls.Add(1)
		return plannerResponse(t, "ask_user", map[string]string{"question": "Which selected operation matters most?"}), nil
	}))
	result, err := p.Run(context.Background(), PlannerRequest{TaskID: f.id, Key: "question"})
	if err != nil || result.Status != "waiting_user" || calls.Load() != 1 {
		t.Fatal(result, err, calls.Load())
	}
	if _, err := p.Run(context.Background(), PlannerRequest{TaskID: f.id, Key: "still-waiting"}); !errors.Is(err, plannersdk.ErrWaitingUser) || calls.Load() != 1 {
		t.Fatal("waiting user caused another model call", err, calls.Load())
	}
}

func TestPlannerRuntimeAcknowledgesOnlyMessagesAtDecisionBoundary(t *testing.T) {
	var f fixture
	var firstID, lateID string
	var calls atomic.Int32
	caller := factoryCaller(func(_ context.Context, request spark.ChatRequest) (*spark.ChatResponse, error) {
		joined := ""
		for _, message := range request.Messages {
			joined += message.Content
		}
		if calls.Add(1) == 1 {
			if !strings.Contains(joined, "Original boundary instruction") || strings.Contains(joined, "Late boundary instruction") {
				return nil, errors.New("wrong first decision message set")
			}
			r, err := f.service.AddMessage(context.Background(), MessageRequest{Command: f.cmd("late-message"), Text: "Late boundary instruction"})
			if err != nil {
				return nil, err
			}
			lateID = r.EntityID
			return plannerResponse(t, "get_task_context", map[string]int{"offset": 0, "limit": 1}), nil
		}
		view, err := f.service.Get(context.Background(), f.id)
		if err != nil {
			return nil, err
		}
		for _, message := range view.Document.Messages {
			if message.ID == firstID && !message.Applied || message.ID == lateID && message.Applied {
				return nil, errors.New("messages acknowledged outside their returned response boundary")
			}
		}
		if !strings.Contains(joined, "Late boundary instruction") {
			return nil, errors.New("late message missing from next decision")
		}
		return plannerFinish(t, "Both queued instructions were considered."), nil
	})
	var p *Planner
	f, p, _, _ = plannerRuntimeFixture(t, caller)
	message, err := f.service.AddMessage(context.Background(), MessageRequest{Command: f.cmd("initial-message"), Text: "Original boundary instruction"})
	if err != nil {
		t.Fatal(err)
	}
	firstID = message.EntityID
	result, err := p.Run(context.Background(), PlannerRequest{TaskID: f.id, Key: "message-boundaries"})
	if err != nil || result.Status != "completed" || calls.Load() != 2 {
		t.Fatal(result, err)
	}
	view, _ := f.service.Get(context.Background(), f.id)
	for _, message := range view.Document.Messages {
		if (message.ID == firstID || message.ID == lateID) && !message.Applied {
			t.Fatal("valid response did not acknowledge delivered message", message)
		}
	}
}

func TestPlannerRuntimeStaleSelectionDoesNotAcknowledgeOrDispatch(t *testing.T) {
	var f fixture
	var calls atomic.Int32
	caller := factoryCaller(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
		calls.Add(1)
		changed := addPolicy(t, f, fixturePolicy)
		view, err := f.service.Get(context.Background(), f.id)
		if err != nil {
			return nil, err
		}
		if _, err := f.service.SelectInputs(context.Background(), SelectInputsRequest{Command: f.cmd("changed-selection"), InputRefs: view.Document.Task.InputRefs, ConstraintsRef: changed}); err != nil {
			return nil, err
		}
		return plannerResponse(t, "propose_plan", plannerPlanArguments(f)), nil
	})
	var p *Planner
	f, p, _, _ = plannerRuntimeFixture(t, caller)
	if _, err := f.service.AddMessage(context.Background(), MessageRequest{Command: f.cmd("instruction"), Text: "Use only the selected source"}); err != nil {
		t.Fatal(err)
	}
	result, err := p.Run(context.Background(), PlannerRequest{TaskID: f.id, Key: "stale-selection"})
	if err != nil || result.Status != "failed" || calls.Load() != 1 {
		t.Fatal(result, err, calls.Load())
	}
	view, _ := f.service.Get(context.Background(), f.id)
	if view.Document.Task.PlanVersion != 0 || len(view.Document.Delegations) != 0 || view.Document.Messages[0].Applied {
		t.Fatal("stale response acknowledged input or dispatched work", view.Document)
	}
}

func TestPlannerRuntimeParallelObserversSurviveObserverCancellation(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	f, p, _, _ := plannerRuntimeFixture(t, factoryCaller(func(ctx context.Context, _ spark.ChatRequest) (*spark.ChatResponse, error) {
		calls.Add(1)
		close(entered)
		select {
		case <-release:
			return plannerFinish(t, "Preparation observed once."), nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}))
	observer, cancel := context.WithCancel(context.Background())
	first := make(chan error, 1)
	go func() { _, err := p.Run(observer, PlannerRequest{TaskID: f.id, Key: "shared"}); first <- err }()
	<-entered
	second := make(chan PlannerObservation, 1)
	secondErr := make(chan error, 1)
	go func() {
		value, err := p.Run(context.Background(), PlannerRequest{TaskID: f.id, Key: "shared"})
		second <- value
		secondErr <- err
	}()
	cancel()
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	close(release)
	result := <-second
	if err := <-secondErr; err != nil || result.Status != "completed" || calls.Load() != 1 {
		t.Fatal(result, err, calls.Load())
	}
}

func TestPlannerRuntimeStopCancelsAcceptedModelAndPreservesMessage(t *testing.T) {
	entered := make(chan struct{})
	var calls atomic.Int32
	f, p, _, _ := plannerRuntimeFixture(t, factoryCaller(func(ctx context.Context, _ spark.ChatRequest) (*spark.ChatResponse, error) {
		calls.Add(1)
		close(entered)
		<-ctx.Done()
		return nil, ctx.Err()
	}))
	if _, err := f.service.AddMessage(context.Background(), MessageRequest{Command: f.cmd("unseen-message"), Text: "Retain this until valid response"}); err != nil {
		t.Fatal(err)
	}
	result := make(chan PlannerObservation, 1)
	errCh := make(chan error, 1)
	go func() {
		value, err := p.Run(context.Background(), PlannerRequest{TaskID: f.id, Key: "stop-run"})
		result <- value
		errCh <- err
	}()
	<-entered
	if stop, err := f.service.Stop(context.Background(), f.cmd("user-stop")); err != nil || !stop.Accepted {
		t.Fatal(stop, err)
	}
	observed := <-result
	if err := <-errCh; err != nil || observed.Status != "interrupted" || calls.Load() != 1 {
		t.Fatal(observed, err)
	}
	view, _ := f.service.Get(context.Background(), f.id)
	if !view.StopRequested || view.Document.Messages[0].Applied || view.Document.Task.PlanVersion != 0 {
		t.Fatal(view.Document)
	}
}

func TestPlannerRuntimeBatchesLargeEscapedMessagesWithoutLosingQueue(t *testing.T) {
	var f fixture
	var calls atomic.Int32
	const count = 16
	caller := factoryCaller(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
		call := calls.Add(1)
		view, err := f.service.Get(context.Background(), f.id)
		if err != nil {
			return nil, err
		}
		applied, selected := 0, 0
		for _, message := range view.Document.Messages {
			if message.Applied {
				applied++
			}
		}
		for _, turn := range view.Document.PlannerTurns {
			if turn.Status == "running" {
				selected = len(turn.Decisions[len(turn.Decisions)-1].MessageIDs)
			}
		}
		if selected == 0 || call == 1 && selected != 1 {
			return nil, errors.New("encoded message batch was not bounded or made no progress")
		}
		if applied+selected == count {
			return plannerFinish(t, "The complete bounded message queue was considered."), nil
		}
		return plannerResponse(t, "get_task_context", map[string]int{"offset": 0, "limit": 1}), nil
	})
	var p *Planner
	f, p, _, _ = plannerRuntimeFixture(t, caller)
	for i := 0; i < count; i++ {
		text := strings.Repeat("x", 4096)
		if i == 0 {
			text = strings.Repeat("<", 4096)
		}
		if _, err := f.service.AddMessage(context.Background(), MessageRequest{Command: f.cmd("batch-" + uuid.NewString()), Text: text}); err != nil {
			t.Fatal(err)
		}
	}
	result, err := p.Run(context.Background(), PlannerRequest{TaskID: f.id, Key: "large-message-queue"})
	if err != nil || result.Status != "completed" || calls.Load() < 3 || calls.Load() > 6 {
		t.Fatal(result, err, calls.Load())
	}
	view, _ := f.service.Get(context.Background(), f.id)
	for _, message := range view.Document.Messages {
		if !message.Applied {
			t.Fatal("large message was dropped or not delivered", message.ID)
		}
	}
}

func TestPlannerRuntimeWorstEscapedGoalAndSingleMessageFitSeparately(t *testing.T) {
	var calls atomic.Int32
	f, p, _, _ := plannerRuntimeFixture(t, factoryCaller(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
		calls.Add(1)
		return plannerFinish(t, "The bounded goal and queued message were considered."), nil
	}))
	text := strings.Repeat("\x01", 4096)
	if _, err := f.service.ReviseGoal(context.Background(), ReviseGoalRequest{Command: f.cmd("escaped-goal"), Goal: text, Reason: "Exercise the accepted UTF-8 boundary"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.AddMessage(context.Background(), MessageRequest{Command: f.cmd("escaped-message"), Text: text}); err != nil {
		t.Fatal(err)
	}
	result, err := p.Run(context.Background(), PlannerRequest{TaskID: f.id, Key: "escaped-goal-and-message"})
	if err != nil || result.Status != "completed" || calls.Load() != 1 {
		t.Fatal(result, err, calls.Load())
	}
	view, _ := f.service.Get(context.Background(), f.id)
	if !view.Document.Messages[0].Applied {
		t.Fatal("maximum escaped message could not make progress")
	}
}

func TestPlannerRuntimeGoalChangedDuringInitialSnapshotCannotReachModel(t *testing.T) {
	var calls atomic.Int32
	f, p, _, _ := plannerRuntimeFixture(t, factoryCaller(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
		calls.Add(1)
		return plannerFinish(t, "This stale goal must never reach inference."), nil
	}))
	if _, err := f.service.AddMessage(context.Background(), MessageRequest{Command: f.cmd("retain-goal-message"), Text: "Keep the selected goal consistent"}); err != nil {
		t.Fatal(err)
	}
	var armed atomic.Bool
	model := p.model
	p.model = func(ctx context.Context, taskID string, size int) (RoleModel, error) {
		value, err := model(ctx, taskID, size)
		armed.Store(true)
		return value, err
	}
	revised := make(chan error, 1)
	f.store.getHook = func() {
		if !armed.CompareAndSwap(true, false) {
			return
		}
		_, err := f.service.ReviseGoal(context.Background(), ReviseGoalRequest{Command: f.cmd("race-goal"), Goal: "The explicitly revised user goal", Reason: "User changed the goal during snapshot observation"})
		revised <- err
	}
	result, err := p.Run(context.Background(), PlannerRequest{TaskID: f.id, Key: "initial-goal-race"})
	if changed := <-revised; changed != nil {
		t.Fatal(changed)
	}
	if err != nil || result.Status != "failed" || calls.Load() != 0 {
		t.Fatal("stale initial goal reached inference", result, err, calls.Load())
	}
	view, _ := f.service.Get(context.Background(), f.id)
	if view.Document.Messages[0].Applied || view.Document.Task.Goal != "The explicitly revised user goal" {
		t.Fatal(view.Document.Task, view.Document.Messages)
	}
}

func TestPlannerRuntimeRefreshesSelectionChangedDuringInitialSnapshot(t *testing.T) {
	var currentPolicy, currentInput string
	var calls atomic.Int32
	var previousPolicy string
	var originalInput string
	f, p, _, originalInput := plannerRuntimeFixture(t, factoryCaller(func(_ context.Context, request spark.ChatRequest) (*spark.ChatResponse, error) {
		calls.Add(1)
		if err := plannerBindingRequestReferences(request, currentInput, originalInput, currentPolicy, previousPolicy); err != nil {
			return nil, err
		}
		fresh := false
		for _, message := range request.Messages {
			fresh = fresh || strings.Contains(message.Content, currentPolicy) && strings.Contains(message.Content, currentInput)
		}
		if !fresh {
			return nil, errors.New("the fresh decision boundary omitted changed selection")
		}
		return plannerFinish(t, "The current selected inputs and constraints were considered."), nil
	}))
	previousPolicy = f.constraints
	policy, err := f.service.GetSnapshot(context.Background(), f.id, f.constraints)
	if err != nil {
		t.Fatal(err)
	}
	currentPolicy = uuid.NewString()
	policy.ID = currentPolicy
	if err := f.service.PutSnapshot(context.Background(), *policy); err != nil {
		t.Fatal(err)
	}
	input, err := f.service.GetSnapshot(context.Background(), f.id, originalInput)
	if err != nil {
		t.Fatal(err)
	}
	currentInput = uuid.NewString()
	input.ID = currentInput
	if err := f.service.PutSnapshot(context.Background(), *input); err != nil {
		t.Fatal(err)
	}
	var armed atomic.Bool
	model := p.model
	p.model = func(ctx context.Context, taskID string, size int) (RoleModel, error) {
		value, err := model(ctx, taskID, size)
		armed.Store(true)
		return value, err
	}
	changed := make(chan error, 1)
	f.store.getHook = func() {
		if !armed.CompareAndSwap(true, false) {
			return
		}
		_, err := f.service.SelectInputs(context.Background(), SelectInputsRequest{Command: f.cmd("race-selection"), InputRefs: []string{currentInput}, ConstraintsRef: currentPolicy})
		changed <- err
	}
	result, err := p.Run(context.Background(), PlannerRequest{TaskID: f.id, Key: "initial-selection-race"})
	if selectionErr := <-changed; selectionErr != nil {
		t.Fatal(selectionErr)
	}
	if err != nil || result.Status != "failed" || calls.Load() != 0 {
		t.Fatal("stale fixed schemas reached inference after initial selection changed", result, err, calls.Load())
	}
	preparedCollectorExited(t, f)
	view, err := f.service.Get(context.Background(), f.id)
	if err != nil || len(view.Document.PlannerTurns[result.TurnID].Decisions) != 0 || len(view.Document.Delegations) != 0 {
		t.Fatal("stale initial binding opened a decision or dispatched a child", view, err)
	}
	// A separate interaction rebuilds its fixed native schemas from current
	// references; it does not reuse the failed turn or its stale tool catalog.
	p.model = model
	fresh, err := p.Run(context.Background(), PlannerRequest{TaskID: f.id, Key: "fresh-selection-after-initial-race"})
	if err != nil || fresh.Status != "completed" || fresh.TurnID == result.TurnID || calls.Load() != 1 {
		t.Fatal("fresh interaction did not advertise the changed selected references", fresh, err, calls.Load())
	}
}
