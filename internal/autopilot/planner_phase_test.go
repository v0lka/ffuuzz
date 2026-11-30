package autopilot

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"github.com/google/uuid"
	spark "github.com/v0lka/sp4rk/llm"
)

func TestPlannerPhaseContextUsesPersistedStartStateAndIndependentStop(t *testing.T) {
	for _, test := range []struct {
		name, phase      string
		state            contract.State
		started, stopped bool
		allowed          bool
	}{
		{"planning", "planning", contract.Planning, false, false, false},
		{"ready", "awaiting_user_start", contract.Ready, false, false, false},
		{"executing", "executing", contract.Running, true, false, true},
		{"unapproved_running", "running", contract.Running, false, false, false},
		{"pre_start_question", "waiting_user", contract.WaitingUser, false, false, false},
		{"execution_question", "waiting_user", contract.WaitingUser, true, false, false},
		{"stopping", "stopping", contract.Stopping, true, true, false},
		{"stop_before_journal", "executing", contract.Running, true, true, false},
		{"pre_start_stop", "awaiting_user_start", contract.Ready, false, true, false},
		{"completed", "completed", contract.Completed, true, false, false},
		{"cancelled_before_start", "cancelled", contract.Cancelled, false, true, false},
		{"interrupted", "interrupted", contract.Interrupted, true, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			view := &contract.View{StopRequested: test.stopped, Document: contract.Document{Task: contract.Task{ID: uuid.NewString(), State: test.state}}}
			if test.started {
				view.Document.Task.StartedAt = time.Now().UTC()
			}
			want := plannerPhaseProjection{Phase: test.phase, StartApproved: test.started, ExecutionAllowed: test.allowed}
			if actual := projectPlannerPhase(view); actual != want {
				t.Fatal("phase did not preserve durable Start/state/Stop distinctions", actual, want)
			}
			raw, err := plannerBoundaryContext(view, view.Document.Task.GoalVersion, view.Document.Task.PlanVersion, []contract.Message{})
			if err != nil {
				t.Fatal(err)
			}
			var actual plannerPhaseProjection
			var fields map[string]json.RawMessage
			if json.Unmarshal([]byte(raw), &actual) != nil || json.Unmarshal([]byte(raw), &fields) != nil || actual != want || fields["phase"] == nil || fields["start_approved"] == nil || fields["execution_allowed"] == nil {
				t.Fatal("fresh boundary omitted or changed trusted phase fields", raw, actual, want)
			}
		})
	}
}

func TestPlannerPhaseToolsKeepFullCatalogAndSeparateInteractionSlices(t *testing.T) {
	planner := &Planner{}
	view := &contract.View{Document: contract.Document{Task: contract.Task{ID: uuid.NewString(), State: contract.Ready, InputRefs: []string{uuid.NewString()}, ConstraintsRef: uuid.NewString()}}}
	before := planner.phaseTools(view.Document.Task.ID, uuid.NewString(), uuid.NewString(), view)
	var preStart []string
	for _, tool := range before {
		preStart = append(preStart, tool.Name())
	}
	if !reflect.DeepEqual(preStart, []string{"get_task_context", "inspect_inputs", "ask_user", "propose_plan", "request_task_stop"}) {
		t.Fatal("pre-Start tools advertised execution or lost planning capabilities", preStart)
	}
	view.Document.Task.StartedAt, view.Document.Task.State = time.Now().UTC(), contract.Running
	view.Document.Task.ApprovedConstraintsRef = view.Document.Task.ConstraintsRef
	after := planner.phaseTools(view.Document.Task.ID, uuid.NewString(), uuid.NewString(), view)
	var execution, catalog []string
	for _, tool := range after {
		execution = append(execution, tool.Name())
	}
	for _, tool := range planner.tools(view.Document.Task.ID, uuid.NewString(), uuid.NewString()) {
		catalog = append(catalog, tool.Name())
	}
	if !reflect.DeepEqual(execution, []string{"delegate_role", "get_step_result", "get_task_context", "ask_user", "inspect_inputs", "propose_plan", "request_task_stop"}) || !reflect.DeepEqual(catalog, []string{"get_task_context", "inspect_inputs", "ask_user", "propose_plan", "delegate_role", "get_step_result", "request_task_stop"}) {
		t.Fatal("a planning interaction mutated the trusted execution catalog", execution, catalog)
	}
	for _, tool := range after {
		if tool.Name() == "propose_plan" && !strings.Contains(tool.Description(), "To execute pending work use delegate_role") {
			t.Fatal("execution tool guidance encouraged republishing the saved plan")
		}
	}
	var retained []string
	for _, tool := range before {
		retained = append(retained, tool.Name())
	}
	if !reflect.DeepEqual(retained, preStart) {
		t.Fatal("starting another interaction changed an existing phase tool slice", retained, preStart)
	}
}

func TestPlannerPhaseCapabilityDoesNotGrantPolicyPermissionOrBypassStop(t *testing.T) {
	f, planner, childCalls, _ := plannerRuntimeFixture(t, factoryCaller(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
		return plannerFinish(t, "This test invokes no model"), nil
	}))
	if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("plan"), Plan: contract.Plan{Version: 1, ConstraintsRef: f.constraints, Steps: f.steps}}); err != nil {
		t.Fatal(err)
	}
	if err := planner.authorize(context.Background(), f.id, "delegate_role"); !errors.Is(err, contract.ErrPermission) {
		t.Fatal("hidden pre-Start delegation lost its independent authorization guard", err)
	}
	if _, err := planner.roles.DelegateRole(context.Background(), DelegateRoleRequest{TaskID: f.id, PlanVersion: 1, StepID: f.steps[0].ID}); !errors.Is(err, contract.ErrStopped) {
		t.Fatal("pre-Start role factory admitted hidden execution", err)
	}
	if _, err := f.service.Start(context.Background(), StartRequest{Command: f.cmd("start"), PlanVersion: 1, ConstraintsRef: f.constraints}); err != nil {
		t.Fatal(err)
	}
	view, _ := f.service.Get(context.Background(), f.id)
	if phase := projectPlannerPhase(view); !phase.StartApproved || !phase.ExecutionAllowed || phase.Phase != "executing" {
		t.Fatal("explicit Start did not enable the execution phase", phase)
	}
	if err := planner.authorize(context.Background(), f.id, "delegate_role"); err != nil {
		t.Fatal("explicitly permitted delegation was not restored after Start", err)
	}
	policy := addPolicy(t, f, fixturePolicy) // No Planner delegation permission.
	if _, err := f.service.ApproveConstraints(context.Background(), ApproveConstraintsRequest{Command: f.cmd("narrow-policy"), ConstraintsRef: policy, Limits: view.Document.Task.Limits}); err != nil {
		t.Fatal(err)
	}
	view, _ = f.service.Get(context.Background(), f.id)
	if !projectPlannerPhase(view).ExecutionAllowed {
		t.Fatal("phase capability was incorrectly substituted for tool policy")
	}
	if err := planner.authorize(context.Background(), f.id, "delegate_role"); !errors.Is(err, contract.ErrPermission) {
		t.Fatal("execution phase bypassed current tool permission", err)
	}
	if err := f.store.RequestStop(context.Background(), f.id); err != nil {
		t.Fatal(err)
	}
	view, _ = f.service.Get(context.Background(), f.id)
	if phase := projectPlannerPhase(view); !phase.StartApproved || phase.ExecutionAllowed || view.Document.Task.State != contract.Running {
		t.Fatal("independent Stop was confused with journaled execution state", phase, view.Document.Task)
	}
	if err := planner.authorize(context.Background(), f.id, "delegate_role"); !errors.Is(err, contract.ErrStopped) {
		t.Fatal("unrepaired Stop latch lost authorization precedence", err)
	}
	if _, err := planner.roles.DelegateRole(context.Background(), DelegateRoleRequest{TaskID: f.id, PlanVersion: 1, StepID: f.steps[0].ID}); !errors.Is(err, contract.ErrStopped) || childCalls.Load() != 0 {
		t.Fatal("phase advertisement bypassed role ownership/Stop admission", err, childCalls.Load())
	}
}
