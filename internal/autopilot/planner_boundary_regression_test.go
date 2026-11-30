package autopilot

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	plannersdk "ffuuzz/internal/autopilot/planner"
	"ffuuzz/internal/autopilot/roles"
	"github.com/google/uuid"
	spark "github.com/v0lka/sp4rk/llm"
	"github.com/v0lka/sp4rk/tools"
)

func TestStrictPlannerBindingRejectsAnotherSelectedSnapshotBeforeModelOrDelegation(t *testing.T) {
	f, plannedID := selectedPlannerFixture(t)
	otherID := uuid.NewString()
	if err := f.service.PutSnapshot(context.Background(), contract.Snapshot{ID: otherID, TaskID: f.id, Kind: "input", Content: []byte(`{"selected":"other authorized input"}`), ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.SelectInputs(context.Background(), SelectInputsRequest{Command: f.cmd("select-both"), InputRefs: []string{plannedID, otherID}, ConstraintsRef: f.constraints}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("strict-plan"), Plan: strictPlannerPlan(f)}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Start(context.Background(), StartRequest{Command: f.cmd("start"), PlanVersion: 1, ConstraintsRef: f.constraints}); err != nil {
		t.Fatal(err)
	}
	expected, err := f.service.ResolveStepInput(context.Background(), f.id, 1, f.steps[0].ID)
	if err != nil || len(expected.Sources) != 1 || expected.Sources[0].ID != plannedID {
		t.Fatal("fixture did not freeze the planned selected snapshot", expected, err)
	}
	var models, toolBindings, cleanups atomic.Int32
	ports := RolePorts{
		Prepare: func(context.Context, RolePreparation) (roles.RoleInput, error) {
			return roles.RoleInput{Sources: []roles.Source{{Kind: "snapshot", ID: otherID}}}, nil
		},
		Model: func(context.Context, string, int) (RoleModel, error) {
			models.Add(1)
			return RoleModel{}, contract.ErrRoleUnavailable
		},
		Tools: func(context.Context, RoleBinding) ([]tools.Tool, error) {
			toolBindings.Add(1)
			return []tools.Tool{}, nil
		},
		ValidateResult: func(context.Context, RoleBinding, *contract.RoleResult) error { return nil },
		Cleanup:        func(context.Context, RoleBinding) error { cleanups.Add(1); return nil },
	}
	factory, err := NewRoleFactory(f.service, ports, RoleFactoryOptions{ContextTokens: 16384})
	if err != nil {
		t.Fatal(err)
	}
	observed, err := factory.DelegateRole(context.Background(), DelegateRoleRequest{TaskID: f.id, PlanVersion: 1, StepID: f.steps[0].ID})
	if !errors.Is(err, contract.ErrPermission) || observed.DelegationID != "" || models.Load() != 0 || toolBindings.Load() != 0 || cleanups.Load() != 0 {
		t.Fatal("host preparation replaced the accepted source binding", observed, err, models.Load(), toolBindings.Load(), cleanups.Load())
	}
	view, err := f.service.Get(context.Background(), f.id)
	if err != nil || len(view.Document.Delegations) != 0 || view.Document.Task.Usage.ChildLaunches != 0 || view.Document.Steps[f.steps[0].ID].Status != "pending" {
		t.Fatal("rejected preparation consumed or accepted the step", view, err)
	}
}

func TestWaitingUserPermitsAcceptedChildReadsButDeniesNewEffects(t *testing.T) {
	for _, role := range []string{"recon", "fuzzer"} {
		t.Run(role, func(t *testing.T) {
			f := foundation(t, false, 1)
			f.steps[0].Role = role
			f.constraints = addPolicy(t, f, strings.Replace(fixturePolicy, `"tools":{"recon":["inspect_inputs"]}`, `"tools":{"recon":["inspect_inputs","get_endpoint_tree"],"fuzzer":["create_campaign","start_campaign","get_campaign_status","get_campaign_run","wait_campaign_run","stop_campaign"]}`, 1))
			if _, err := f.service.PutPlan(context.Background(), PutPlanRequest{Command: f.cmd("plan"), Plan: contract.Plan{Version: 1, ConstraintsRef: f.constraints, Steps: f.steps}}); err != nil {
				t.Fatal(err)
			}
			if _, err := f.service.Start(context.Background(), StartRequest{Command: f.cmd("start"), PlanVersion: 1, ConstraintsRef: f.constraints}); err != nil {
				t.Fatal(err)
			}
			d, err := f.service.AcceptDelegation(context.Background(), AcceptDelegationRequest{Command: f.cmd("accepted-child"), PlanVersion: 1, StepID: f.steps[0].ID})
			if err != nil {
				t.Fatal(err)
			}
			var actionID string
			if role == "fuzzer" {
				action, err := f.service.AcceptAction(context.Background(), AcceptActionRequest{Command: f.cmd("existing-work"), StepID: f.steps[0].ID, Kind: "campaign_start"})
				if err != nil {
					t.Fatal(err)
				}
				actionID = action.EntityID
				if _, err := f.service.AttachResource(context.Background(), AttachResourceRequest{Command: f.cmd("existing-run"), ActionID: actionID, Kind: "run", ResourceID: uuid.NewString(), RunID: uuid.NewString()}); err != nil {
					t.Fatal(err)
				}
				for _, name := range []string{"create_campaign", "start_campaign"} {
					if err := f.service.AuthorizeTool(context.Background(), f.id, d.EntityID, name); err != nil {
						t.Fatal("fixture did not authorize the effect before the question", name, err)
					}
				}
			}
			if _, err := f.service.AskQuestion(context.Background(), MessageRequest{Command: f.cmd("question"), Text: "Which operation should follow?"}); err != nil {
				t.Fatal(err)
			}
			readTools := []string{"inspect_inputs", "get_endpoint_tree"}
			if role == "fuzzer" {
				readTools = []string{"get_campaign_status", "get_campaign_run", "wait_campaign_run", "stop_campaign"}
			}
			for _, name := range readTools {
				if err := f.service.AuthorizeTool(context.Background(), f.id, d.EntityID, name); err != nil {
					t.Fatal("a pending question blocked already accepted observation/control", name, err)
				}
			}
			if role == "fuzzer" {
				for _, name := range []string{"create_campaign", "start_campaign"} {
					if err := f.service.AuthorizeTool(context.Background(), f.id, d.EntityID, name); !errors.Is(err, contract.ErrPermission) {
						t.Fatal("pending question allowed new effect", name, err)
					}
				}
			}
			for _, kind := range []string{"campaign_create", "campaign_start"} {
				if _, err := f.service.AcceptAction(context.Background(), AcceptActionRequest{Command: f.cmd("blocked-" + kind), StepID: f.steps[0].ID, Kind: kind}); err == nil {
					t.Fatal("pending question durably admitted a new effect", kind)
				}
			}
			view, err := f.service.Get(context.Background(), f.id)
			expectedActions := 0
			if role == "fuzzer" {
				expectedActions = 1
			}
			if err != nil || view.Document.Task.State != contract.WaitingUser || len(view.Document.Actions) != expectedActions || actionID != "" && view.Document.Actions[actionID].Status != "running" {
				t.Fatal("question changed previously accepted work or admitted another action", view, err)
			}
		})
	}
}

func TestPlannerQuestionOnLastIterationStillWaitsWithoutInference(t *testing.T) {
	var calls atomic.Int32
	f, planner, childCalls, _ := plannerRuntimeFixture(t, factoryCaller(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
		calls.Add(1)
		return plannerResponse(t, "ask_user", map[string]string{"question": "Which selected operation matters most?"}), nil
	}))
	planner.options.MaxSteps = 1
	observed, err := planner.Run(context.Background(), PlannerRequest{TaskID: f.id, Key: "last-iteration-question"})
	if err != nil || observed.Status != "waiting_user" || observed.Reply != "Which selected operation matters most?" || calls.Load() != 1 || childCalls.Load() != 0 {
		t.Fatal("SDK step exhaustion concealed a committed question", observed, err, calls.Load(), childCalls.Load())
	}
	view, err := f.service.Get(context.Background(), f.id)
	if err != nil || view.Document.Task.State != contract.WaitingUser || len(view.Document.PlannerTurns[observed.TurnID].Decisions) != 1 || len(view.Document.Delegations) != 0 {
		t.Fatal("last iteration changed task state or opened another decision", view, err)
	}
	if _, err := planner.Run(context.Background(), PlannerRequest{TaskID: f.id, Key: "must-not-infer"}); !errors.Is(err, plannersdk.ErrWaitingUser) || calls.Load() != 1 {
		t.Fatal("waiting_user triggered a new model call", err, calls.Load())
	}
}
