package autopilot

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"ffuuzz/internal/autopilot/contract"
	"github.com/google/uuid"
	spark "github.com/v0lka/sp4rk/llm"
)

// These are actual native Conductor requests at the application boundary. The
// production Recon host/runner reads the fixture's selected immutable inventory;
// no HTTP transport, PostgreSQL or real model participates in this regression.
func TestWorkspaceNativePlannerPhasesCoverPlanMessageAnswerAndExplicitStart(t *testing.T) {
	const guidance = "Keep the accepted saved-input inspection plan unchanged."
	const answer = "The selected saved operation is the intended input."
	var f fixture
	var calls atomic.Int32
	caller := factoryCaller(func(_ context.Context, request spark.ChatRequest) (*spark.ChatResponse, error) {
		call := calls.Add(1)
		phase, executing := "awaiting_user_start", false
		if call == 1 {
			phase = "planning"
		} else if call >= 4 {
			phase, executing = "executing", true
		}
		if err := nativePlannerPhaseRequest(request, phase, executing); err != nil {
			return nil, err
		}
		switch call {
		case 1:
			return plannerResponse(t, "propose_plan", plannerPlanArguments(f)), nil
		case 2:
			if !nativePlannerPhaseContains(request, guidance) {
				return nil, fmt.Errorf("pre-Start Message wake lost its delivered guidance")
			}
			return plannerResponse(t, "ask_user", map[string]string{"question": "Is this the intended selected saved operation?"}), nil
		case 3:
			if !nativePlannerPhaseContains(request, answer) {
				return nil, fmt.Errorf("pre-Start Answer wake lost its delivered answer")
			}
			return plannerFinish(t, "The clarification is retained; Start is still required."), nil
		case 4:
			return plannerResponse(t, "delegate_role", map[string]any{"plan_version": 1, "step_id": f.steps[0].ID}), nil
		case 5:
			if !nativePlannerPhaseContains(request, "Selected immutable operation inspected") {
				return nil, fmt.Errorf("native Planner did not receive the committed real Recon observation")
			}
			return plannerResponse(t, "get_step_result", map[string]string{"step_id": f.steps[0].ID}), nil
		case 6:
			return plannerFinish(t, "The selected Recon result is committed."), nil
		default:
			return nil, fmt.Errorf("unexpected extra native Planner interaction %d", call)
		}
	})
	var planner *Planner
	var childCalls *atomic.Int32
	f, planner, childCalls, _ = plannerRuntimeFixture(t, caller)
	workspace := &Workspace{service: f.service, planner: planner, reports: reportServiceEmptyPorts(t), runners: map[string]*workspaceRun{}}
	accepted, err := workspace.Plan(context.Background(), f.id, uuid.NewString())
	if err != nil || !accepted.Accepted {
		t.Fatal("native planning was not durably accepted", accepted, err)
	}
	view := workspaceAwait(t, f, func(v *contract.View) bool {
		return v.Document.Task.State == contract.Ready && !workspacePlannerActive(&v.Document)
	})
	if calls.Load() != 1 || childCalls.Load() != 0 || len(view.Document.Delegations) != 0 || !view.Document.Task.StartedAt.IsZero() || view.Document.Task.ApprovedConstraintsRef != "" {
		t.Fatal("pre-Start native planning accepted execution authority", view.Document.Task, calls.Load(), childCalls.Load())
	}

	// Message/Answer wake the bounded Workspace runner without PlanningOnly=true.
	// Their actual task state must still produce the pre-Start native tool set.
	message, err := workspace.Message(context.Background(), f.id, uuid.NewString(), contract.AutopilotMessageRequest{ExpectedRevision: view.Document.Task.Revision, Text: guidance})
	if err != nil || !message.Accepted {
		t.Fatal("pre-Start message was not accepted", message, err)
	}
	view = workspaceAwait(t, f, func(v *contract.View) bool {
		return v.Document.Task.State == contract.WaitingUser && !workspacePlannerActive(&v.Document)
	})
	questionID := ""
	for _, message := range view.Document.Messages {
		if message.Kind == "question" {
			questionID = message.ID
		}
	}
	if questionID == "" || calls.Load() != 2 || childCalls.Load() != 0 {
		t.Fatal("Message wake did not retain its pre-Start question", view.Document.Messages, calls.Load(), childCalls.Load())
	}
	answered, err := workspace.Answer(context.Background(), f.id, uuid.NewString(), contract.AutopilotAnswerRequest{ExpectedRevision: view.Document.Task.Revision, QuestionID: questionID, Text: answer})
	if err != nil || !answered.Accepted {
		t.Fatal("pre-Start answer was not accepted", answered, err)
	}
	view = workspaceAwait(t, f, func(v *contract.View) bool {
		if v.Document.Task.State != contract.Ready || workspacePlannerActive(&v.Document) || calls.Load() != 3 {
			return false
		}
		for _, message := range v.Document.Messages {
			if message.Kind == "answer" && message.QuestionID == questionID && message.Applied {
				return true
			}
		}
		return false
	})
	if !view.Document.Task.StartedAt.IsZero() || view.Document.Task.ApprovedConstraintsRef != "" || view.Document.Task.ReportRef != "" || view.Document.ReportSeal != nil || len(view.Document.Delegations) != 0 || childCalls.Load() != 0 || view.Document.Task.Usage.ChildLaunches != 0 {
		t.Fatal("Answer wake automatically started or completed the task", view.Document.Task, childCalls.Load())
	}
	started, err := workspace.Start(context.Background(), f.id, uuid.NewString(), contract.AutopilotStartRequest{ExpectedRevision: view.Document.Task.Revision, PlanVersion: 1, ConstraintsRef: f.constraints})
	if err != nil || !started.Accepted {
		t.Fatal("explicit user Start was not accepted", started, err)
	}
	view = workspaceAwait(t, f, func(v *contract.View) bool { return v.Document.Task.State.Terminal() })
	delegation, found := findDelegation(&view.Document, f.steps[0].ID)
	if view.Document.Task.State != contract.Partial || view.Document.Task.StartedAt.IsZero() || view.Document.Task.ApprovedConstraintsRef != f.constraints || calls.Load() != 6 || childCalls.Load() != 2 || len(view.Document.Delegations) != 1 || !found || delegation.Status != "completed" || delegation.Result == nil || delegation.CleanupPending {
		t.Fatal("explicit Start did not expose execution tools and commit real Recon", view.Document.Task, delegation, calls.Load(), childCalls.Load())
	}
	report, err := f.service.GetTaskReport(context.Background(), f.id, view.Document.Task.ReportRef)
	if err != nil || !report.ReporterRequired || !report.Fallback || report.CompletionEligible {
		t.Fatal("Recon-only fixture silently bypassed required Reporter", report, err)
	}
}

func TestNativePlannerHiddenPreStartResponseDoesNotDispatchOrAcknowledge(t *testing.T) {
	for _, name := range []string{"delegate_role", "get_step_result"} {
		t.Run(name, func(t *testing.T) {
			var f fixture
			var calls atomic.Int32
			var returnedHiddenCall atomic.Bool
			var planner *Planner
			var childCalls *atomic.Int32
			f, planner, childCalls, _ = plannerRuntimeFixture(t, factoryCaller(func(_ context.Context, request spark.ChatRequest) (*spark.ChatResponse, error) {
				calls.Add(1)
				if err := nativePlannerPhaseRequest(request, "awaiting_user_start", false); err != nil {
					return nil, err
				}
				arguments := map[string]any{"step_id": f.steps[0].ID}
				if name == "delegate_role" {
					arguments["plan_version"] = 1
				}
				returnedHiddenCall.Store(true)
				return plannerResponse(t, name, arguments), nil
			}))
			if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("ready-hidden-tool"), Plan: contract.Plan{Version: 1, ConstraintsRef: f.constraints, Steps: f.steps}}); err != nil {
				t.Fatal(err)
			}
			message, err := f.service.AddMessage(context.Background(), MessageRequest{Command: f.cmd("pending-hidden-tool-message"), Text: "Retain this guidance until a valid response considers it."})
			if err != nil {
				t.Fatal(err)
			}
			// PlanningOnly is deliberately false, as in Message/Answer wakeups.
			observed, err := planner.Run(context.Background(), PlannerRequest{TaskID: f.id, Key: "hidden-pre-start-" + name})
			if err != nil || observed.Status != "failed" || observed.Failure == nil || calls.Load() != 1 || childCalls.Load() != 0 || !returnedHiddenCall.Load() {
				t.Fatal("unadvertised native call was not rejected", observed, err, calls.Load(), childCalls.Load())
			}
			view, err := f.service.Get(context.Background(), f.id)
			if err != nil {
				t.Fatal(err)
			}
			turn := view.Document.PlannerTurns[observed.TurnID]
			if len(turn.Decisions) != 1 || turn.Decisions[0].Acknowledged || len(view.Document.Delegations) != 0 || view.Document.Task.State != contract.Ready || !view.Document.Task.StartedAt.IsZero() || view.Document.Task.Usage.ChildLaunches != 0 {
				t.Fatal("hidden tool accepted a decision, child or Start", turn, view.Document.Task)
			}
			messageRetained := false
			for _, retained := range view.Document.Messages {
				if retained.ID == message.EntityID {
					messageRetained = true
					if retained.Applied {
						t.Fatal("hidden tool response acknowledged pending guidance")
					}
				}
			}
			if !messageRetained {
				t.Fatal("hidden tool response lost pending guidance")
			}
		})
	}
}

type nativePlannerPhaseProjection struct {
	Phase            string `json:"phase"`
	StartApproved    *bool  `json:"start_approved"`
	ExecutionAllowed *bool  `json:"execution_allowed"`
}

func nativePlannerPhaseRequest(request spark.ChatRequest, expected string, execution bool) error {
	if request.CallPurpose != spark.CallPurposeExecutor || len(request.Messages) == 0 || request.Messages[0].Role != "system" {
		return fmt.Errorf("phase projection was not observed through native Conductor")
	}
	advertised := map[string]bool{}
	for _, tool := range request.Tools {
		advertised[tool.Name] = true
	}
	expectedCount := 6
	if execution {
		expectedCount = 8
	}
	if len(request.Tools) != expectedCount || len(advertised) != expectedCount {
		return fmt.Errorf("native %s phase has an unexpected tool catalogue", expected)
	}
	for _, name := range []string{"get_task_context", "inspect_inputs", "ask_user", "propose_plan", "request_task_stop", "finish"} {
		if !advertised[name] {
			return fmt.Errorf("native %s phase omitted %s", expected, name)
		}
	}
	for _, name := range []string{"delegate_role", "get_step_result"} {
		if advertised[name] != execution {
			return fmt.Errorf("native %s phase advertised %s=%v", expected, name, advertised[name])
		}
	}
	for i := len(request.Messages) - 1; i >= 0; i-- {
		message := request.Messages[i]
		var phase nativePlannerPhaseProjection
		if message.Role == "user" && json.Unmarshal([]byte(message.Content), &phase) == nil && phase.Phase != "" {
			if phase.Phase != expected || phase.StartApproved == nil || *phase.StartApproved != execution || phase.ExecutionAllowed == nil || *phase.ExecutionAllowed != execution {
				return fmt.Errorf("latest native phase has incorrect Start authority: %+v", phase)
			}
			return nil
		}
	}
	return fmt.Errorf("latest native decision has no explicit phase")
}

func nativePlannerPhaseContains(request spark.ChatRequest, text string) bool {
	for _, message := range request.Messages {
		if strings.Contains(message.Content, text) {
			return true
		}
	}
	return false
}
