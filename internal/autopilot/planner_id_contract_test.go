package autopilot

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
	"github.com/google/uuid"
	spark "github.com/v0lka/sp4rk/llm"
)

func plannerSetContractID(value any, path []any, id string) {
	for _, part := range path[:len(path)-1] {
		switch part := part.(type) {
		case string:
			value = value.(map[string]any)[part]
		case int:
			value = value.([]any)[part]
		}
	}
	switch last := path[len(path)-1].(type) {
	case string:
		value.(map[string]any)[last] = id
	case int:
		value.([]any)[last] = id
	}
}

func TestPlannerAdvertisedIdentifierSchemasMatchCanonicalHostAdmission(t *testing.T) {
	canonical := "1277a110-4c9d-4e0c-8ae1-0bd5fbd831ee"
	plan := map[string]any{"version": 1, "constraints_ref": uuid.NewString(), "steps": []any{
		map[string]any{"id": uuid.NewString(), "role": "recon", "objective": "Inspect selected input", "input": map[string]any{"input_sources": []any{map[string]any{"kind": "snapshot", "id": uuid.NewString()}}}, "depends_on": []any{}, "required": true},
		map[string]any{"id": uuid.NewString(), "role": "triage", "objective": "Inspect retained result", "input": map[string]any{"input_sources": []any{map[string]any{"kind": "step_result", "step_id": uuid.NewString()}}}, "depends_on": []any{uuid.NewString()}, "required": true},
	}}
	schemas := map[string][]byte{}
	for _, tool := range (&Planner{}).tools(uuid.NewString(), uuid.NewString(), uuid.NewString()) {
		schemas[tool.Name()] = tool.InputSchema()
	}
	for _, field := range []struct {
		name, tool string
		args       map[string]any
		path       []any
	}{
		{"constraints", "propose_plan", plan, []any{"constraints_ref"}},
		{"new_step", "propose_plan", plan, []any{"steps", 0, "id"}},
		{"snapshot_source", "propose_plan", plan, []any{"steps", 0, "input", "input_sources", 0, "id"}},
		{"result_source", "propose_plan", plan, []any{"steps", 1, "input", "input_sources", 0, "step_id"}},
		{"dependency", "propose_plan", plan, []any{"steps", 1, "depends_on", 0}},
		{"inspect_snapshot", "inspect_inputs", map[string]any{"snapshot_id": canonical, "view": "inventory", "offset": 0, "limit": 1}, []any{"snapshot_id"}},
		{"delegate_step", "delegate_role", map[string]any{"plan_version": 1, "step_id": canonical}, []any{"step_id"}},
		{"read_step", "get_step_result", map[string]any{"step_id": canonical}, []any{"step_id"}},
	} {
		t.Run(field.name, func(t *testing.T) {
			schema, _, err := roles.CompileToolSchema(schemas[field.tool])
			if err != nil {
				t.Fatal(err)
			}
			for _, candidate := range []struct {
				name, id string
				valid    bool
			}{
				{"canonical", canonical, true},
				{"nil_uuid", uuid.Nil.String(), true},
				{"canonical_any_version", "12345678-1234-1234-1234-123456789abc", true},
				{"slug", "recon-1", false},
				{"uppercase", strings.ToUpper(canonical), false},
				{"compact", strings.ReplaceAll(canonical, "-", ""), false},
				{"urn", "urn:uuid:" + canonical, false},
				{"braces", "{" + canonical + "}", false},
				{"whitespace", " " + canonical, false},
				{"non_hex", "z" + canonical[1:], false},
			} {
				t.Run(candidate.name, func(t *testing.T) {
					args := copyJSON(field.args)
					plannerSetContractID(args, field.path, candidate.id)
					value, err := roles.ParseToolJSON(factoryJSON(t, args))
					if err != nil {
						t.Fatal(err)
					}
					accepted := schema.Validate(value) == nil
					if accepted != candidate.valid || validID(candidate.id) != candidate.valid {
						t.Fatalf("advertised admission=%t host admission=%t expected=%t for %q", accepted, validID(candidate.id), candidate.valid, candidate.id)
					}
				})
			}
		})
	}
}

func TestPlannerNativeUUIDAdmissionRejectsLabelsBeforeAcknowledgingGuidance(t *testing.T) {
	for _, kind := range []string{"slug", "canonical"} {
		t.Run(kind, func(t *testing.T) {
			var f fixture
			var calls atomic.Int32
			f, planner, childCalls, _ := plannerRuntimeFixture(t, factoryCaller(func(_ context.Context, request spark.ChatRequest) (*spark.ChatResponse, error) {
				if calls.Add(1) > 1 {
					return plannerFinish(t, "The accepted plan awaits separate user Start"), nil
				}
				args := plannerPlanArguments(f)
				if kind == "slug" {
					args["steps"].([]map[string]any)[0]["id"] = "recon-1"
				}
				found := false
				for _, tool := range request.Tools {
					if tool.Name != "propose_plan" {
						continue
					}
					found = true
					schema, _, err := roles.CompileToolSchema(tool.InputSchema)
					if err != nil {
						return nil, err
					}
					value, err := roles.ParseToolJSON(factoryJSON(t, args))
					if err != nil {
						return nil, err
					}
					if (schema.Validate(value) == nil) != (kind == "canonical") {
						return nil, errors.New("native model schema did not communicate canonical UUID admission")
					}
				}
				if !found {
					return nil, errors.New("native model did not receive the plan contract")
				}
				return plannerResponse(t, "propose_plan", args), nil
			}))
			if _, err := f.service.AddMessage(context.Background(), MessageRequest{Command: f.cmd("guidance"), Text: "Plan only from selected immutable inputs"}); err != nil {
				t.Fatal(err)
			}
			observed, err := planner.Run(context.Background(), PlannerRequest{TaskID: f.id, Key: "canonical-plan"})
			if err != nil {
				t.Fatal(err)
			}
			view, err := f.service.Get(context.Background(), f.id)
			if err != nil || childCalls.Load() != 0 || len(view.Document.Delegations) != 0 || !view.Document.Task.StartedAt.IsZero() {
				t.Fatal("plan schema validation dispatched execution", view, childCalls.Load(), err)
			}
			if kind == "slug" {
				if observed.Status != "failed" || observed.Failure == nil || view.Document.Task.PlanVersion != 0 || view.Document.Messages[0].Applied || calls.Load() != 1 {
					t.Fatal("noncanonical response passed the native acknowledgement/command boundary", observed, view.Document, calls.Load())
				}
			} else if observed.Status != "completed" || view.Document.Task.State != contract.Ready || view.Document.Task.PlanVersion != 1 || view.Document.PlannerTurns[observed.TurnID].PreparedPlanVersion != 1 || !view.Document.Messages[0].Applied || calls.Load() != 1 || view.Document.Plans[0].InputVersion != 1 || view.Document.Plans[0].Steps[0].ID != f.steps[0].ID {
				t.Fatal("canonical plan did not retain its UUID identity and separate Start boundary", observed, view.Document, calls.Load())
			}
		})
	}
}
