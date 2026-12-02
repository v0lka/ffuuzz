package autopilot

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"ffuuzz/internal/autopilot/contract"
	"github.com/google/uuid"
	spark "github.com/v0lka/sp4rk/llm"
)

func noProgressRunningFixture(t *testing.T) fixture {
	t.Helper()
	f, _ := selectedPlannerFixture(t)
	if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("no-progress-original"), Plan: strictPlannerPlan(f)}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Start(context.Background(), StartRequest{Command: f.cmd("no-progress-start"), PlanVersion: 1, ConstraintsRef: f.constraints}); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestPlannerNoProgressProposalPreservesRevisionReceiptsAndBudget(t *testing.T) {
	f := noProgressRunningFixture(t)
	before, _ := f.service.Get(context.Background(), f.id)
	plan := strictPlannerPlan(f)
	plan.Version = 2
	plan.Steps = copyJSON(plan.Steps)
	plan.Steps[0].Input = []byte(" \n" + string(plan.Steps[0].Input) + "\n ")
	attempts := 0
	_, err := f.service.plannerCommand(context.Background(), f.id, "no-progress-repeat", func(cmd Command) (contract.Receipt, error) {
		attempts++
		return f.service.ProposePlan(context.Background(), PutPlanRequest{Command: cmd, Plan: plan})
	})
	after, _ := f.service.Get(context.Background(), f.id)
	if !errors.Is(err, errPlannerNoProgress) || !errors.Is(err, contract.ErrConflict) || attempts != 1 || !reflect.DeepEqual(before.Document, after.Document) {
		t.Fatal("unchanged proposal consumed identity, CAS retries or task budget", err, attempts)
	}
}

func TestPlannerNoProgressGuardPreservesGoalChangesAndMeaningfulPlans(t *testing.T) {
	for _, kind := range []string{"goal_revision", "new_work", "ordered_priority", "pre_start"} {
		t.Run(kind, func(t *testing.T) {
			f := noProgressRunningFixture(t)
			plan := strictPlannerPlan(f)
			plan.Version = 2
			switch kind {
			case "goal_revision":
				if _, err := f.service.ReviseGoal(context.Background(), ReviseGoalRequest{Command: f.cmd("new-goal"), Goal: "Inspect the same inputs under the revised user objective", Reason: "Trusted goal revision"}); err != nil {
					t.Fatal(err)
				}
			case "new_work":
				step := f.steps[0]
				step.ID, step.Objective = plannerStepID(f.id, 2), "Inspect newly identified coverage gaps"
				plan.Steps = append(append([]contract.Step{}, plan.Steps...), step)
			case "ordered_priority":
				plan.Steps = []contract.Step{f.steps[1], f.steps[0]}
			case "pre_start":
				f, _ = selectedPlannerFixture(t)
				if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("pre-start-original"), Plan: strictPlannerPlan(f)}); err != nil {
					t.Fatal(err)
				}
				plan = strictPlannerPlan(f)
				plan.Version = 2
			}
			command := f.cmd("meaningful-replan")
			receipt, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: command, Plan: plan})
			if err != nil {
				t.Fatal("no-progress guard rejected a legitimate plan", err)
			}
			duplicate, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: command, Plan: plan})
			view, _ := f.service.Get(context.Background(), f.id)
			if err != nil || duplicate != receipt || view.Document.Task.PlanVersion != 2 || view.Document.Task.Usage.Replans != 1 {
				t.Fatal("accepted replan lost exactly-once receipt or budget semantics", receipt, duplicate, err)
			}
			if kind == "goal_revision" {
				plan.Version = 3
				if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("covered-goal-repeat"), Plan: plan}); !errors.Is(err, errPlannerNoProgress) {
					t.Fatal("one goal revision authorized repeated unchanged plan versions", err)
				}
			}
		})
	}
}

func TestPlannerExecutionFailureBriefIsBoundedAndDoesNotExposePrivateErrors(t *testing.T) {
	view := executionContextView(12)
	for i, step := range view.Document.Plans[0].Steps {
		code := "MODEL_ARGUMENTS_INVALID"
		if i == 1 {
			code = "PRIVATE_ERROR_CODE_CANARY"
		}
		delegation := contract.Delegation{ID: uuid.NewString(), StepID: step.ID, Status: "failed", Failure: &contract.RoleFailure{Code: code, Message: "PRIVATE_ERROR_MESSAGE_CANARY"}, CleanupPending: i == 0}
		view.Document.Delegations[delegation.ID] = delegation
	}
	resourceID := uuid.NewString()
	view.Document.Resources[resourceID] = contract.Resource{ID: resourceID, Status: "unknown"}
	brief := projectPlannerExecution(view)
	if brief.FailedStepCount != 12 || len(brief.FailedSteps) != 8 || !brief.FailedStepsTruncated || !brief.OwnedWorkPending || brief.CandidateCount != 0 || !brief.FailedSteps[0].CleanupPending || brief.FailedSteps[1].FailureCode != "OPERATION_FAILED" {
		t.Fatal("failure summary omitted blocked work or exceeded its bounded page", brief)
	}
	for i, failure := range brief.FailedSteps {
		if failure.ID != view.Document.Plans[0].Steps[i].ID || failure.Role != "recon" || failure.Status != "failed" {
			t.Fatal("failure summary lost current-plan ordering or role identity")
		}
	}
	value := struct {
		Goal      string                   `json:"goal"`
		Guidance  string                   `json:"guidance"`
		Execution *plannerExecutionContext `json:"execution_context"`
	}{strings.Repeat("<", 5200), "Preserve this exact user guidance", brief}
	full, _ := json.Marshal(value)
	if len(full) <= 32<<10 {
		value.Goal += strings.Repeat("<", ((32<<10)-len(full))/6+20)
	}
	raw, err := plannerExecutionOutput(value, brief)
	var decoded struct {
		Goal      string                   `json:"goal"`
		Guidance  string                   `json:"guidance"`
		Execution *plannerExecutionContext `json:"execution_context"`
	}
	if err != nil || len(raw) > 32<<10 || json.Unmarshal([]byte(raw), &decoded) != nil || decoded.Goal != value.Goal || decoded.Guidance != value.Guidance || decoded.Execution.FailedStepCount != 12 || !decoded.Execution.FailedStepsTruncated || len(decoded.Execution.FailedSteps) >= 8 || strings.Contains(raw, "PRIVATE_ERROR") {
		t.Fatal("bounded failure projection leaked errors or removed user content", err)
	}
}

func TestPlannerNativeFailureReadsResultThenRejectsNoProgressAndRecovers(t *testing.T) {
	for _, recoverPlan := range []bool{false, true} {
		name := "finish_with_limitation"
		if recoverPlan {
			name = "changed_recovery_plan"
		}
		t.Run(name, func(t *testing.T) {
			var f fixture
			var calls, childCalls atomic.Int32
			f, planner, _, selected := plannerRuntimeFixture(t, factoryCaller(func(_ context.Context, request spark.ChatRequest) (*spark.ChatResponse, error) {
				switch calls.Add(1) {
				case 1:
					return plannerResponse(t, "delegate_role", map[string]any{"plan_version": 1, "step_id": f.steps[0].ID}), nil
				case 2:
					brief, err := executionHandoffLatest(request)
					if err != nil || brief.Execution.FailedStepCount != 1 || len(brief.Execution.FailedSteps) != 1 || brief.Execution.FailedSteps[0].ID != f.steps[0].ID || brief.Execution.FailedSteps[0].FailureCode != "INVALID_ROLE_RESULT" {
						return nil, errors.New("failed role was absent from the next trusted execution boundary")
					}
					return plannerResponse(t, "get_step_result", map[string]string{"step_id": f.steps[0].ID}), nil
				case 3:
					if !nativePlannerPhaseContains(request, `"status":"failed"`) || !nativePlannerPhaseContains(request, "INVALID_ROLE_RESULT") {
						return nil, errors.New("retained failed step result did not expose its safe error")
					}
					args := plannerPlanArguments(f)
					args["version"] = 2
					return plannerResponse(t, "propose_plan", args), nil
				case 4:
					if !nativePlannerPhaseContains(request, "NO_PLAN_PROGRESS") {
						return nil, errors.New("unchanged proposal lacked deterministic recovery feedback")
					}
					if recoverPlan {
						args := plannerPlanArguments(f)
						args["version"] = 2
						args["steps"] = append(args["steps"].([]map[string]any), map[string]any{"id": plannerStepID(f.id, 1), "role": "recon", "objective": "Inspect a distinct coverage question after the failed step", "input": f.steps[0].Input, "depends_on": []string{}, "required": true})
						return plannerResponse(t, "propose_plan", args), nil
					}
				}
				return plannerFinish(t, "The saved role failed; its obligation remains incomplete and no repeated execution was started."), nil
			}))
			planner.roles.ports.Model = func(context.Context, string, int) (RoleModel, error) {
				return RoleModel{ModelIdentity: "openai/fixture", OutputTokens: 1024, Caller: factoryCaller(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
					childCalls.Add(1)
					return plannerResponse(t, "inspect_inputs", map[string]any{"snapshot_id": selected, "offset": 0, "limit": 100}), nil
				})}, nil
			}
			if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("failure-original"), Plan: strictPlannerPlan(f)}); err != nil {
				t.Fatal(err)
			}
			if _, err := f.service.Start(context.Background(), StartRequest{Command: f.cmd("failure-start"), PlanVersion: 1, ConstraintsRef: f.constraints}); err != nil {
				t.Fatal(err)
			}
			observed, err := planner.Run(context.Background(), PlannerRequest{TaskID: f.id, Key: "failure-recovery"})
			view, readErr := f.service.Get(context.Background(), f.id)
			wantCalls, wantVersion, wantSteps, wantReplans := int32(4), int64(1), 1, int64(0)
			if recoverPlan {
				wantCalls, wantVersion, wantSteps, wantReplans = 5, 2, 2, 1
			}
			if err != nil || readErr != nil || observed.Status != "completed" || observed.Failure != nil || calls.Load() != wantCalls || childCalls.Load() != 1 || view.Document.Task.State != contract.Running || view.Document.Task.PlanVersion != wantVersion || len(view.Document.Steps) != wantSteps || view.Document.Task.Usage.Replans != wantReplans || len(view.Document.Delegations) != 1 || view.Document.Steps[f.steps[0].ID].Status != "failed" {
				t.Fatal("error-driven flow repeated work, spent no-op capacity or lost meaningful recovery", observed, err, readErr, calls.Load(), childCalls.Load())
			}
		})
	}
}
