package autopilot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"ffuuzz/internal/autopilot/contract"
	"github.com/google/uuid"
	spark "github.com/v0lka/sp4rk/llm"
)

type executionHandoffEnvelope struct {
	Phase       string                   `json:"phase"`
	Goal        string                   `json:"goal"`
	UserMessage []contract.Message       `json:"user_messages"`
	Execution   *plannerExecutionContext `json:"execution_context"`
}

func executionHandoffLatest(request spark.ChatRequest) (executionHandoffEnvelope, error) {
	for i := len(request.Messages) - 1; i >= 0; i-- {
		message := request.Messages[i]
		var envelope executionHandoffEnvelope
		if message.Role == "user" && json.Unmarshal([]byte(message.Content), &envelope) == nil && envelope.Phase != "" {
			if envelope.Phase != "executing" || envelope.Execution == nil {
				return executionHandoffEnvelope{}, errors.New("native execution boundary omitted its accepted work references")
			}
			return envelope, nil
		}
	}
	return executionHandoffEnvelope{}, errors.New("native request has no authoritative execution boundary")
}

func TestExecutionHandoffFirstResponseDelegatesCurrentIDBeyondCompletedPrefix(t *testing.T) {
	var f fixture
	var expectedGoal string
	var calls atomic.Int32
	f, planner, children, _ := plannerRuntimeFixture(t, factoryCaller(func(_ context.Context, request spark.ChatRequest) (*spark.ChatResponse, error) {
		boundary, err := executionHandoffLatest(request)
		if err != nil {
			return nil, err
		}
		brief := boundary.Execution
		if brief.CurrentPlanVersion != 1 || brief.PlanStepCount != 10 || brief.OwnedWorkPending {
			return nil, fmt.Errorf("native boundary has wrong current-plan accounting: %+v", brief)
		}
		if calls.Add(1) == 1 {
			authorityPackets, preservedGoals := 0, 0
			for _, message := range request.Messages {
				var initial executionHandoffEnvelope
				if message.Role != "user" || json.Unmarshal([]byte(message.Content), &initial) != nil {
					continue
				}
				if initial.Goal != "" {
					if initial.Goal != expectedGoal {
						return nil, errors.New("lean initial context changed the accepted user goal")
					}
					preservedGoals++
				}
				if initial.Execution != nil {
					authorityPackets++
				}
			}
			if preservedGoals != 1 || authorityPackets != 1 || brief.CandidateCount != 1 || len(brief.CandidateSteps) != 1 || brief.CandidateSteps[0].ID != f.steps[0].ID || brief.CandidateSteps[0].Role != "recon" {
				return nil, errors.New("latest trusted boundary lost the later accepted Recon ID or initial goal preservation")
			}
			// The very first decision can use the accepted ID directly. No
			// extra get_task_context/inspect_inputs Planner round trip is needed.
			return plannerResponse(t, "delegate_role", map[string]any{"plan_version": brief.CurrentPlanVersion, "step_id": brief.CandidateSteps[0].ID}), nil
		}
		if brief.CandidateCount != 0 || len(brief.CandidateSteps) != 0 {
			return nil, errors.New("next decision reused stale pending IDs after native Recon committed")
		}
		return plannerFinish(t, "The accepted saved-input step completed."), nil
	}))
	steps := []contract.Step{}
	for i := range 9 {
		step := f.steps[0]
		step.ID, step.Objective = uuid.NewString(), fmt.Sprintf("Earlier saved analysis %d", i)
		steps = append(steps, step)
	}
	steps = append(steps, f.steps[0])
	if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("handoff-plan"), Plan: contract.Plan{Version: 1, ConstraintsRef: f.constraints, Steps: steps}}); err != nil {
		t.Fatal(err)
	}
	// Earlier completion is saved fixture data; the later pending step runs
	// through actual native RoleFactory/Recon and its immutable inventory.
	f.store.mu.Lock()
	view := f.store.docs[f.id]
	for _, planned := range steps[:9] {
		step := view.Document.Steps[planned.ID]
		step.Status = "completed"
		view.Document.Steps[step.ID] = step
	}
	f.store.docs[f.id] = view
	f.store.mu.Unlock()
	expectedGoal = view.Document.Task.Goal
	if _, err := f.service.Start(context.Background(), StartRequest{Command: f.cmd("explicit-start"), PlanVersion: 1, ConstraintsRef: f.constraints}); err != nil {
		t.Fatal(err)
	}
	observed, err := planner.Run(context.Background(), PlannerRequest{TaskID: f.id, Key: "first-execution-handoff"})
	if err != nil || observed.Status != "completed" || observed.Failure != nil || calls.Load() != 2 || children.Load() != 2 {
		t.Fatal("current accepted candidate did not reach the native Recon role", observed, err, calls.Load(), children.Load())
	}
	current, _ := f.service.Get(context.Background(), f.id)
	delegation, found := findDelegation(&current.Document, f.steps[0].ID)
	if current.Document.Steps[f.steps[0].ID].Status != "completed" || len(current.Document.Delegations) != 1 || !found || delegation.Status != "completed" || delegation.PlanVersion != 1 || current.Document.Task.Usage.ChildLaunches != 1 || current.Document.Task.State != contract.Running || current.Document.Task.PlanVersion != 1 || len(current.Document.Plans) != 1 || current.Document.Task.Usage.Replans != 0 || current.Document.Task.Goal != expectedGoal {
		t.Fatal("handoff repeated saved work or completed the whole task", current.Document)
	}
}

func TestExecutionHandoffReplanRefreshesIDsAndRejectsRetiredStep(t *testing.T) {
	var f fixture
	var calls atomic.Int32
	var newID string
	f, planner, children, _ := plannerRuntimeFixture(t, factoryCaller(func(_ context.Context, request spark.ChatRequest) (*spark.ChatResponse, error) {
		boundary, err := executionHandoffLatest(request)
		if err != nil {
			return nil, err
		}
		brief := boundary.Execution
		switch calls.Add(1) {
		case 1:
			if brief.CurrentPlanVersion != 1 || brief.NextPlanVersion != 2 || brief.CandidateCount != 1 || brief.CandidateSteps[0].ID != f.steps[0].ID {
				return nil, fmt.Errorf("initial accepted-plan references were lost: %+v", brief)
			}
			step := f.steps[0]
			step.ID, step.Objective, step.Required = newID, "Inspect the revised selected-input objective", true
			return plannerResponse(t, "propose_plan", map[string]any{"version": brief.NextPlanVersion, "constraints_ref": f.constraints, "steps": []map[string]any{{"id": step.ID, "role": step.Role, "objective": step.Objective, "input": step.Input, "depends_on": step.DependsOn, "required": step.Required}}}), nil
		case 2, 3:
			if brief.CurrentPlanVersion != 2 || brief.NextPlanVersion != 3 || brief.PlanStepCount != 1 || brief.CandidateCount != 1 || len(brief.CandidateSteps) != 1 || brief.CandidateSteps[0].ID != newID {
				return nil, fmt.Errorf("replan or failed stale dispatch advertised old step identities: %+v", brief)
			}
			stepID := f.steps[0].ID
			if calls.Load() == 3 {
				stepID = brief.CandidateSteps[0].ID
			}
			return plannerResponse(t, "delegate_role", map[string]any{"plan_version": brief.CurrentPlanVersion, "step_id": stepID}), nil
		default:
			if brief.CurrentPlanVersion != 2 || brief.CandidateCount != 0 || len(brief.CandidateSteps) != 0 {
				return nil, errors.New("committed replan result was still advertised as pending")
			}
			return plannerFinish(t, "Only the current accepted step ran."), nil
		}
	}))
	newID = plannerStepID(f.id, 1)
	f.steps[0].Required = false // Explicitly optional old work may be retired.
	if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("optional-plan"), Plan: contract.Plan{Version: 1, ConstraintsRef: f.constraints, Steps: f.steps}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Start(context.Background(), StartRequest{Command: f.cmd("explicit-start"), PlanVersion: 1, ConstraintsRef: f.constraints}); err != nil {
		t.Fatal(err)
	}
	observed, err := planner.Run(context.Background(), PlannerRequest{TaskID: f.id, Key: "updated-execution-handoff"})
	if err != nil || observed.Status != "completed" || observed.Failure != nil || calls.Load() != 4 || children.Load() != 2 {
		t.Fatal("replanned candidate identity did not retain scoped execution", observed, err, calls.Load(), children.Load())
	}
	view, _ := f.service.Get(context.Background(), f.id)
	if view.Document.Task.PlanVersion != 2 || view.Document.Task.Usage.Replans != 1 || len(view.Document.Delegations) != 1 || view.Document.Steps[newID].Status != "completed" || view.Document.Steps[f.steps[0].ID].Status != "pending" || view.Document.Task.State != contract.Running {
		t.Fatal("a stale historical ID acquired new execution authority", view.Document)
	}
}

func TestExecutionHandoffPreservesEscapedGoalAndExactLargeMessageBatches(t *testing.T) {
	var f fixture
	var calls atomic.Int32
	goal := strings.Repeat("\x01", 4096)
	expected, delivered := map[string]string{}, map[string]bool{}
	f, planner, children, _ := plannerRuntimeFixture(t, factoryCaller(func(_ context.Context, request spark.ChatRequest) (*spark.ChatResponse, error) {
		boundary, err := executionHandoffLatest(request)
		if err != nil {
			return nil, err
		}
		seenGoal := false
		for _, message := range request.Messages {
			if strings.Contains(message.Content, f.service.epoch) {
				return nil, errors.New("private runtime epoch reached the model")
			}
			var content executionHandoffEnvelope
			if message.Role == "user" && json.Unmarshal([]byte(message.Content), &content) == nil {
				seenGoal = seenGoal || content.Goal == goal
				if len(message.Content) > 32<<10 {
					return nil, errors.New("a trusted model context exceeded its bounded envelope")
				}
			}
		}
		if !seenGoal || len(boundary.UserMessage) == 0 {
			return nil, errors.New("bounded execution handoff lost the goal or selected message IDs")
		}
		for _, message := range boundary.UserMessage {
			if expected[message.ID] != message.Text || delivered[message.ID] {
				return nil, errors.New("a message was truncated, substituted or redelivered after acknowledgement")
			}
			delivered[message.ID] = true
		}
		call := calls.Add(1)
		brief := boundary.Execution
		if call == 1 {
			if brief.CandidateCount != 1 || len(brief.CandidateSteps) != 1 || brief.CandidateSteps[0].ID != f.steps[0].ID {
				return nil, errors.New("large user content hid the current accepted step")
			}
			return plannerResponse(t, "delegate_role", map[string]any{"plan_version": brief.CurrentPlanVersion, "step_id": brief.CandidateSteps[0].ID}), nil
		}
		if brief.CandidateCount != 0 {
			return nil, errors.New("new boundary did not refresh completed handoff state")
		}
		if len(delivered) == len(expected) {
			return plannerFinish(t, "All exact saved guidance batches were considered."), nil
		}
		return plannerResponse(t, "get_step_result", map[string]string{"step_id": f.steps[0].ID}), nil
	}))
	if _, err := f.service.ReviseGoal(context.Background(), ReviseGoalRequest{Command: f.cmd("escaped-goal"), Goal: goal, Reason: "Exercise bounded execution context with full escaped user text"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("escaped-plan"), Plan: contract.Plan{Version: 1, ConstraintsRef: f.constraints, Steps: f.steps}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Start(context.Background(), StartRequest{Command: f.cmd("explicit-start"), PlanVersion: 1, ConstraintsRef: f.constraints}); err != nil {
		t.Fatal(err)
	}
	for i := range 16 {
		text := strings.Repeat("x", 4096)
		if i == 0 {
			text = strings.Repeat("<", 4096)
		}
		receipt, err := f.service.AddMessage(context.Background(), MessageRequest{Command: f.cmd(fmt.Sprintf("large-guidance-%d", i)), Text: text})
		if err != nil {
			t.Fatal(err)
		}
		expected[receipt.EntityID] = text
	}
	observed, err := planner.Run(context.Background(), PlannerRequest{TaskID: f.id, Key: "escaped-execution-handoff"})
	preparedCollectorExited(t, f)
	if err != nil || observed.Status != "completed" || observed.Failure != nil || len(delivered) != 16 || calls.Load() < 3 || calls.Load() > 6 || children.Load() != 2 {
		t.Fatal("execution briefing lost bounded user content or repeated the real child", observed, err, len(delivered), calls.Load(), children.Load())
	}
	view, _ := f.service.Get(context.Background(), f.id)
	if len(view.Document.Messages) != 16 || workspaceUnappliedMessages(&view.Document) || view.Document.Task.Goal != goal || len(view.Document.Delegations) != 1 {
		t.Fatal("durable user text was replaced while fitting execution references", view.Document.Task, view.Document.Messages)
	}
}
