package autopilot

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"ffuuzz/internal/autopilot/contract"
	plannersdk "ffuuzz/internal/autopilot/planner"
	spark "github.com/v0lka/sp4rk/llm"
)

func TestPlannerPreparedRejectedDAGCanBeCorrectedWithinSameTurn(t *testing.T) {
	var f fixture
	var calls atomic.Int32
	f, planner, children, _ := plannerRuntimeFixture(t, factoryCaller(func(_ context.Context, request spark.ChatRequest) (*spark.ChatResponse, error) {
		n := calls.Add(1)
		if n > 2 {
			t.Fatal("correction exceeded its two model decisions")
		}
		args := plannerPlanArguments(f)
		if n == 1 {
			steps := args["steps"].([]map[string]any)
			steps[0]["depends_on"] = []string{steps[0]["id"].(string)}
		} else {
			v, err := f.service.Get(context.Background(), f.id)
			if err != nil || v.Document.Task.PlanVersion != 0 || len(v.Document.Plans) != 0 || len(v.Document.Steps) != 0 || len(v.Document.Delegations) != 0 || v.Document.Task.Usage.Replans != 0 {
				t.Fatal("rejected proposal changed durable work", err)
			}
			found := false
			for _, m := range request.Messages {
				found = found || m.Role == "tool" && m.Content != ""
			}
			if !found {
				t.Fatal("corrective decision lacked its tool observation")
			}
		}
		return plannerResponse(t, "propose_plan", args), nil
	}))
	observed, err := planner.Run(context.Background(), PlannerRequest{TaskID: f.id, Key: "reject-dag-then-correct"})
	preparedCollectorExited(t, f)
	if err != nil || observed.Status != "completed" || observed.Failure != nil || observed.Reply != preparedHostReply || calls.Load() != 2 || children.Load() != 0 {
		t.Fatal("proven pre-write rejection poisoned the preparation", observed, err, calls.Load())
	}
	v, err := f.service.Get(context.Background(), f.id)
	if err != nil || v.Document.Task.State != contract.Ready || len(v.Document.Plans) != 1 || v.Document.Task.PlanVersion != 1 || !v.Document.Task.StartedAt.IsZero() {
		t.Fatal("correction did not retain exactly one unstarted plan", err)
	}
}

func TestPlannerPreparedRepeatedInvalidDAGKeepsDecisionLimit(t *testing.T) {
	var f fixture
	var calls atomic.Int32
	f, planner, children, _ := plannerRuntimeFixture(t, factoryCaller(func(_ context.Context, _ spark.ChatRequest) (*spark.ChatResponse, error) {
		calls.Add(1)
		args := plannerPlanArguments(f)
		steps := args["steps"].([]map[string]any)
		steps[0]["depends_on"] = []string{steps[0]["id"].(string)}
		return plannerResponse(t, "propose_plan", args), nil
	}))
	planner.options.MaxSteps = 3
	observed, err := planner.Run(context.Background(), PlannerRequest{TaskID: f.id, Key: "rejected-dag-limit"})
	preparedCollectorExited(t, f)
	v, readErr := f.service.Get(context.Background(), f.id)
	if err != nil || readErr != nil || observed.Status == "completed" || calls.Load() != 3 || children.Load() != 0 || len(v.Document.Plans) != 0 || v.Document.Task.PlanVersion != 0 || v.Document.Task.Usage.Replans != 0 {
		t.Fatal("rejected content exceeded its decision budget or became a plan", observed, err, calls.Load())
	}
}

func TestPlannerPreparedProducerRoleFeedbackAllowsCorrectTriage(t *testing.T) {
	var f fixture
	var calls atomic.Int32
	f, planner, children, _ := plannerRuntimeFixture(t, factoryCaller(func(_ context.Context, request spark.ChatRequest) (*spark.ChatResponse, error) {
		n := calls.Add(1)
		if n > 2 {
			t.Fatal("role correction exceeded two decisions")
		}
		if n == 2 {
			feedback := false
			for _, m := range request.Messages {
				feedback = feedback || m.Role == "tool" && strings.Contains(m.Content, "PLAN_SOURCE_ROLE_INVALID") && strings.Contains(m.Content, plannersdk.PlanSourceRoleMessage)
			}
			if !feedback {
				t.Fatal("native correction did not receive closed producer-role guidance")
			}
		}
		args := plannerPlanArguments(f)
		steps := args["steps"].([]map[string]any)
		for i, role := range []string{"fuzzer", "triage"} {
			if i == 1 && n == 1 {
				role = "fuzzer"
			}
			predecessor := plannerStepID(f.id, i)
			steps = append(steps, map[string]any{"id": plannerStepID(f.id, i+1), "role": role, "objective": "Assess the accepted predecessor", "input": contract.PlanStepInput{InputSources: []contract.InputBinding{{Kind: "step_result", StepID: predecessor}}}, "depends_on": []string{predecessor}, "required": true})
		}
		args["steps"] = steps
		return plannerResponse(t, "propose_plan", args), nil
	}))
	observed, err := planner.Run(context.Background(), PlannerRequest{TaskID: f.id, Key: "correct-producer-role"})
	preparedCollectorExited(t, f)
	if err != nil || observed.Status != "completed" || calls.Load() != 2 || children.Load() != 0 {
		t.Fatal("corrected source roles were not accepted", observed, err, calls.Load())
	}
	v, err := f.service.Get(context.Background(), f.id)
	if err != nil || len(v.Document.Plans) != 1 || len(v.Document.Steps) != 3 || v.Document.Plans[0].Steps[2].Role != "triage" || !v.Document.Task.StartedAt.IsZero() {
		t.Fatal("producer correction changed the requested unstarted graph", err)
	}
}
