package autopilot

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
	"github.com/google/uuid"
	spark "github.com/v0lka/sp4rk/llm"
)

func TestPlannerAdvertisedInputGrammarMatchesHostParser(t *testing.T) {
	schema, _, err := roles.CompileToolSchema([]byte(plannerPlanSchema))
	if err != nil {
		t.Fatal(err)
	}
	snapshot, result := uuid.NewString(), uuid.NewString()
	source := map[string]any{"kind": "snapshot", "id": snapshot}
	resultSource := map[string]any{"kind": "step_result", "step_id": result}
	check := func(t *testing.T, role string, input map[string]any, valid bool, completion string) {
		t.Helper()
		step := contract.Step{ID: uuid.NewString(), Role: role, Objective: "Inspect selected immutable inputs", Input: factoryJSON(t, input), DependsOn: []string{}, Required: true}
		plan := map[string]any{"version": 1, "constraints_ref": uuid.NewString(), "steps": []any{map[string]any{"id": step.ID, "role": step.Role, "objective": step.Objective, "input": input, "depends_on": step.DependsOn, "required": step.Required}}}
		value, err := roles.ParseToolJSON(factoryJSON(t, plan))
		if err != nil {
			t.Fatal(err)
		}
		schemaErr := schema.Validate(value)
		parsed, parserErr := parsePlanStepInput(step)
		if (schemaErr == nil) != valid || (parserErr == nil) != valid {
			t.Fatalf("role=%s expected valid=%t schema=%v host=%v input=%s", role, valid, schemaErr, parserErr, step.Input)
		}
		if valid && parsed.CompletionCondition != completion {
			t.Fatalf("host completion=%q expected=%q", parsed.CompletionCondition, completion)
		}
	}
	for _, role := range []string{"recon", "fuzzer", "triage", "reporter"} {
		t.Run(role, func(t *testing.T) {
			t.Run("omitted_completion", func(t *testing.T) {
				completion := ""
				if role == "fuzzer" {
					completion = "run_terminal"
				}
				check(t, role, map[string]any{"input_sources": []any{source}}, role != "triage", completion)
			})
			for _, completion := range []any{"run_terminal", "run_started", "", "other", nil} {
				t.Run("completion_"+string(factoryJSON(t, completion)), func(t *testing.T) {
					valid := role == "fuzzer" && (completion == "run_terminal" || completion == "run_started")
					want, _ := completion.(string)
					check(t, role, map[string]any{"input_sources": []any{source}, "completion_condition": completion}, valid, want)
				})
			}
			t.Run("step_result", func(t *testing.T) {
				completion := ""
				if role == "fuzzer" {
					completion = "run_terminal"
				}
				check(t, role, map[string]any{"input_sources": []any{resultSource}}, role == "fuzzer" || role == "triage", completion)
			})
			t.Run("two_distinct_snapshots", func(t *testing.T) {
				completion := ""
				if role == "fuzzer" {
					completion = "run_terminal"
				}
				check(t, role, map[string]any{"input_sources": []any{source, map[string]any{"kind": "snapshot", "id": uuid.NewString()}}}, role == "recon" || role == "fuzzer", completion)
			})
		})
	}
	for _, test := range []struct {
		name  string
		input map[string]any
		valid bool
	}{
		{"snapshot_missing_id", map[string]any{"input_sources": []any{map[string]any{"kind": "snapshot"}}}, false},
		{"result_missing_step", map[string]any{"input_sources": []any{map[string]any{"kind": "step_result"}}}, false},
		{"snapshot_wrong_reference", map[string]any{"input_sources": []any{map[string]any{"kind": "snapshot", "step_id": result}}}, false},
		{"result_wrong_reference", map[string]any{"input_sources": []any{map[string]any{"kind": "step_result", "id": snapshot}}}, false},
		{"snapshot_both_references", map[string]any{"input_sources": []any{map[string]any{"kind": "snapshot", "id": snapshot, "step_id": result}}}, false},
		{"result_both_references", map[string]any{"input_sources": []any{map[string]any{"kind": "step_result", "id": snapshot, "step_id": result}}}, false},
		{"unknown_source_kind", map[string]any{"input_sources": []any{map[string]any{"kind": "recording", "id": snapshot}}}, false},
		{"unknown_source_field", map[string]any{"input_sources": []any{map[string]any{"kind": "snapshot", "id": snapshot, "path": "/unselected"}}}, false},
		{"duplicate_snapshot", map[string]any{"input_sources": []any{source, copyJSON(source)}}, false},
		{"duplicate_result", map[string]any{"input_sources": []any{resultSource, copyJSON(resultSource)}}, false},
		{"mixed_sources", map[string]any{"input_sources": []any{source, resultSource}}, true},
		{"empty_sources", map[string]any{"input_sources": []any{}}, false},
		{"null_sources", map[string]any{"input_sources": nil}, false},
		{"missing_sources", map[string]any{}, false},
		{"unknown_input_field", map[string]any{"input_sources": []any{source}, "permission": "expanded"}, false},
	} {
		t.Run(test.name, func(t *testing.T) { check(t, "recon", test.input, test.valid, "") })
	}
	for _, count := range []int{64, 65} {
		sources := make([]any, 0, count)
		for range count {
			sources = append(sources, map[string]any{"kind": "snapshot", "id": uuid.NewString()})
		}
		t.Run("source_bound_"+string(factoryJSON(t, count)), func(t *testing.T) {
			check(t, "recon", map[string]any{"input_sources": sources}, count == 64, "")
		})
	}
}

func TestPlannerNativeInputGrammarRejectsBeforeAcknowledgingGuidance(t *testing.T) {
	for _, kind := range []string{"recon_completion", "recon_result_only", "triage_snapshot", "missing_reference", "wrong_reference", "both_references", "duplicate_source", "reporter_result", "reporter_two_snapshots", "valid_recon", "valid_fuzzer"} {
		t.Run(kind, func(t *testing.T) {
			var f fixture
			var calls atomic.Int32
			f, planner, childCalls, _ := plannerRuntimeFixture(t, factoryCaller(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
				if calls.Add(1) > 1 {
					return plannerFinish(t, "The valid plan awaits separate user Start"), nil
				}
				args := plannerPlanArguments(f)
				step := args["steps"].([]map[string]any)[0]
				var input map[string]any
				if err := json.Unmarshal(f.steps[0].Input, &input); err != nil {
					return nil, err
				}
				source := input["input_sources"].([]any)[0].(map[string]any)
				switch kind {
				case "recon_completion":
					input["completion_condition"] = "run_terminal"
				case "recon_result_only":
					input["input_sources"] = []any{map[string]any{"kind": "step_result", "step_id": uuid.NewString()}}
				case "triage_snapshot":
					step["role"] = "triage"
				case "missing_reference":
					delete(source, "id")
				case "wrong_reference":
					source["step_id"] = source["id"]
					delete(source, "id")
				case "both_references":
					source["step_id"] = uuid.NewString()
				case "duplicate_source":
					input["input_sources"] = []any{source, copyJSON(source)}
				case "reporter_result":
					step["role"] = "reporter"
					input["input_sources"] = []any{map[string]any{"kind": "step_result", "step_id": uuid.NewString()}}
				case "reporter_two_snapshots":
					step["role"] = "reporter"
					input["input_sources"] = []any{source, map[string]any{"kind": "snapshot", "id": uuid.NewString()}}
				case "valid_fuzzer":
					step["role"] = "fuzzer"
					input["completion_condition"] = "run_started"
				}
				step["input"] = input
				return plannerResponse(t, "propose_plan", args), nil
			}))
			if _, err := f.service.AddMessage(context.Background(), MessageRequest{Command: f.cmd("guidance"), Text: "Use only the fixed input grammar and await explicit Start"}); err != nil {
				t.Fatal(err)
			}
			observed, err := planner.Run(context.Background(), PlannerRequest{TaskID: f.id, Key: "input-grammar"})
			if err != nil {
				t.Fatal(err)
			}
			view, err := f.service.Get(context.Background(), f.id)
			if err != nil || childCalls.Load() != 0 || len(view.Document.Delegations) != 0 || !view.Document.Task.StartedAt.IsZero() {
				t.Fatal("input grammar validation dispatched execution", view, childCalls.Load(), err)
			}
			if kind != "valid_recon" && kind != "valid_fuzzer" {
				if observed.Status != "failed" || observed.Failure == nil || view.Document.Task.PlanVersion != 0 || view.Document.Messages[0].Applied || calls.Load() != 1 {
					t.Fatal("invalid grammar passed native acknowledgement or plan admission", observed, view.Document, calls.Load())
				}
			} else if observed.Status != "completed" || view.Document.Task.State != contract.Ready || view.Document.Task.PlanVersion != 1 || view.Document.PlannerTurns[observed.TurnID].PreparedPlanVersion != 1 || !view.Document.Messages[0].Applied || calls.Load() != 1 {
				t.Fatal("valid role input grammar did not prepare the plan", observed, view.Document, calls.Load())
			}
		})
	}
}
