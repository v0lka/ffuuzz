package autopilot

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	plannersdk "ffuuzz/internal/autopilot/planner"
	"ffuuzz/internal/autopilot/roles"
	"github.com/google/uuid"
	spark "github.com/v0lka/sp4rk/llm"
)

func plannerBoundPlanArguments(constraints, role string, sources []any) map[string]any {
	return map[string]any{"version": 1, "constraints_ref": constraints, "steps": []map[string]any{{
		"id": uuid.NewString(), "role": role, "objective": "Use only the immutable selected inputs",
		"input": map[string]any{"input_sources": sources}, "depends_on": []string{}, "required": true,
	}}}
}

func plannerBoundIssuedPlanArguments(taskID, constraints, role string, sources []any) map[string]any {
	args := plannerBoundPlanArguments(constraints, role, sources)
	args["steps"].([]map[string]any)[0]["id"] = plannerStepID(taskID, 0)
	return args
}

func plannerBoundAccepts(t *testing.T, raw []byte, arguments any) bool {
	t.Helper()
	schema, _, err := roles.CompileToolSchema(raw)
	if err != nil {
		t.Fatal("bound schema does not compile", err)
	}
	value, err := roles.ParseToolJSON(factoryJSON(t, arguments))
	if err != nil {
		t.Fatal(err)
	}
	return schema.Validate(value) == nil
}

func plannerBoundSchemas(t *testing.T, view *contract.View) map[string]json.RawMessage {
	t.Helper()
	result := map[string]json.RawMessage{}
	for _, tool := range (&Planner{}).phaseToolsPrepared(view.Document.Task.ID, uuid.NewString(), uuid.NewString(), view, nil) {
		if _, _, err := roles.CompileToolSchema(tool.InputSchema()); err != nil {
			t.Fatal("bound tool does not compile", tool.Name(), err)
		}
		result[tool.Name()] = tool.InputSchema()
	}
	return result
}

func TestPlannerBoundSchemasAdmitOnlySelectedInputsAndEffectiveConstraints(t *testing.T) {
	a1, a2, outside, constraints := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	raw := []byte(plannerBoundPlanSchema([]string{a1, a2}, constraints))
	for _, role := range []string{"recon", "fuzzer", "triage"} {
		t.Run(role, func(t *testing.T) {
			for _, candidate := range []struct {
				name, id string
				allowed  bool
			}{{"selected_A1", a1, true}, {"selected_A2", a2, true}, {"unselected_B", outside, false}, {"constraints_is_not_input", constraints, false}} {
				t.Run(candidate.name, func(t *testing.T) {
					args := plannerBoundPlanArguments(constraints, role, []any{map[string]any{"kind": "snapshot", "id": candidate.id}})
					if plannerBoundAccepts(t, raw, args) != (candidate.allowed && role != "triage") {
						t.Fatal("bound snapshot admission does not match the selected set")
					}
				})
			}
			args := plannerBoundPlanArguments(constraints, role, []any{map[string]any{"kind": "snapshot", "id": a1}, map[string]any{"kind": "snapshot", "id": a2}})
			if plannerBoundAccepts(t, raw, args) != (role != "triage") {
				t.Fatal("multi-input snapshot admission does not match the role source contract")
			}
			if role == "triage" {
				args = plannerBoundPlanArguments(constraints, role, []any{map[string]any{"kind": "step_result", "step_id": uuid.NewString()}})
				if !plannerBoundAccepts(t, raw, args) {
					t.Fatal("selected snapshot binding removed Triage's result-source grammar")
				}
			}
			args["constraints_ref"] = outside
			if plannerBoundAccepts(t, raw, args) {
				t.Fatal("a canonical but different constraints reference passed the bound schema")
			}
		})
	}
	for _, started := range []bool{false, true} {
		view := &contract.View{Document: contract.Document{Task: contract.Task{ID: uuid.NewString(), State: contract.Planning, InputRefs: []string{a1, a2}, ConstraintsRef: constraints}}}
		effective := constraints
		if started {
			view.Document.Task.State, view.Document.Task.StartedAt = contract.Running, time.Now()
			view.Document.Task.ApprovedConstraintsRef = uuid.NewString()
			effective = view.Document.Task.ApprovedConstraintsRef
		}
		schemas := plannerBoundSchemas(t, view)
		for _, id := range []string{a1, a2, outside} {
			args := map[string]any{"snapshot_id": id, "view": "inventory", "offset": 0, "limit": 16}
			if plannerBoundAccepts(t, schemas["inspect_inputs"], args) != (id != outside) {
				t.Fatal("inspection did not advertise exactly the selected snapshot domain")
			}
		}
		args := plannerBoundIssuedPlanArguments(view.Document.Task.ID, effective, "recon", []any{map[string]any{"kind": "snapshot", "id": a2}})
		if !plannerBoundAccepts(t, schemas["propose_plan"], args) {
			t.Fatal("the current effective constraints reference was not advertised")
		}
		args["constraints_ref"] = uuid.NewString()
		if plannerBoundAccepts(t, schemas["propose_plan"], args) {
			t.Fatal("the phase-bound proposal schema advertised an unrelated constraints reference")
		}
		if started {
			args["constraints_ref"] = constraints
			if plannerBoundAccepts(t, schemas["propose_plan"], args) {
				t.Fatal("post-Start schema used old plan constraints instead of current approval")
			}
		}
	}
}

func TestPlannerBoundReferencesStillRejectModelStepLabels(t *testing.T) {
	snapshot, constraints := uuid.NewString(), uuid.NewString()
	view := &contract.View{Document: contract.Document{Task: contract.Task{ID: uuid.NewString(), State: contract.Planning, ConstraintsRef: constraints, InputRefs: []string{snapshot}}}}
	schema := plannerBoundSchemas(t, view)["propose_plan"]
	args := plannerBoundIssuedPlanArguments(view.Document.Task.ID, constraints, "recon", []any{map[string]any{"kind": "snapshot", "id": snapshot}})
	if !plannerBoundAccepts(t, schema, args) {
		t.Fatal("the control with exact bound references and a canonical step ID was denied")
	}
	step := args["steps"].([]map[string]any)[0]
	step["id"] = "recon-1"
	if plannerBoundAccepts(t, schema, args) {
		t.Fatal("correct snapshot and constraints references admitted a noncanonical new step label")
	}
	step["id"] = plannerStepID(view.Document.Task.ID, 1)
	if !plannerBoundAccepts(t, schema, args) {
		t.Fatal("correcting only the new step ID to a fresh host-issued canonical UUID did not restore admission")
	}
}

func TestPlannerBoundSchemasPreserveFutureStepsReplansAndReporterSources(t *testing.T) {
	snapshot, report, constraints, producer, consumer := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	raw := []byte(plannerBoundPlanSchema([]string{snapshot}, constraints))
	args := plannerBoundPlanArguments(constraints, "recon", []any{map[string]any{"kind": "snapshot", "id": snapshot}})
	steps := args["steps"].([]map[string]any)
	steps[0]["id"] = producer
	steps = append(steps, map[string]any{"id": consumer, "role": "fuzzer", "objective": "Use a future committed dependency result",
		"input": map[string]any{"input_sources": []any{map[string]any{"kind": "step_result", "step_id": producer}}}, "depends_on": []string{producer}, "required": true})
	args["steps"] = steps
	for _, version := range []int{1, 2, 4} {
		args["version"] = version
		if !plannerBoundAccepts(t, raw, args) {
			t.Fatal("bound sources restricted new step/dependency identities or legitimate plan versions", version)
		}
	}
	for _, refs := range [][]string{{snapshot}, nil} {
		if !plannerBoundAccepts(t, []byte(plannerBoundPlanSchema(refs, constraints)), plannerBoundPlanArguments(constraints, "reporter", []any{map[string]any{"kind": "snapshot", "id": report}})) {
			t.Fatal("Reporter report snapshot was incorrectly restricted to selected input snapshots")
		}
	}
	view := &contract.View{Document: contract.Document{Task: contract.Task{ID: uuid.NewString(), State: contract.Running, StartedAt: time.Now(), InputRefs: []string{snapshot}, ConstraintsRef: constraints, ApprovedConstraintsRef: constraints}}}
	schemas := plannerBoundSchemas(t, view)
	if !plannerBoundAccepts(t, schemas["delegate_role"], map[string]any{"plan_version": 4, "step_id": uuid.NewString()}) ||
		!plannerBoundAccepts(t, schemas["get_step_result"], map[string]any{"step_id": uuid.NewString()}) {
		t.Fatal("binding froze delegation or result reads to the initial candidate list")
	}
}

func TestPlannerBoundReporterSchemaStillRequiresOwnedReportSnapshot(t *testing.T) {
	f, inputID := selectedPlannerFixture(t)
	reportID := uuid.NewString()
	args := plannerBoundPlanArguments(f.constraints, "reporter", []any{map[string]any{"kind": "snapshot", "id": reportID}})
	if !plannerBoundAccepts(t, []byte(plannerBoundPlanSchema([]string{inputID}, f.constraints)), args) {
		t.Fatal("the schema excluded a report source outside the selected input domain")
	}
	var plan contract.Plan
	if json.Unmarshal(factoryJSON(t, args), &plan) != nil {
		t.Fatal("invalid fixture plan")
	}
	if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("missing-bound-report"), Plan: plan}); !errors.Is(err, contract.ErrNotFound) {
		t.Fatal("schema-valid report reference bypassed ownership/kind admission", err)
	}
	plan.Steps[0].Input = factoryJSON(t, contract.PlanStepInput{InputSources: []contract.InputBinding{{Kind: "snapshot", ID: inputID}}})
	if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("wrong-kind-bound-report"), Plan: plan}); !errors.Is(err, contract.ErrInvalid) {
		t.Fatal("a selected input was accepted as a report snapshot", err)
	}
	if err := f.service.PutSnapshot(context.Background(), contract.Snapshot{ID: reportID, TaskID: f.id, Kind: "report", Content: []byte(`{"synthetic":"report"}`), ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	plan.Steps[0].Input = factoryJSON(t, contract.PlanStepInput{InputSources: []contract.InputBinding{{Kind: "snapshot", ID: reportID}}})
	if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("owned-bound-report"), Plan: plan}); err != nil {
		t.Fatal("a task-owned report snapshot outside selected input refs was denied", err)
	}
}

func TestPlannerBoundSchemasHandleEmptySelectionWithoutWildcard(t *testing.T) {
	constraints := uuid.NewString()
	view := &contract.View{Document: contract.Document{Task: contract.Task{ID: uuid.NewString(), State: contract.Planning, ConstraintsRef: constraints, InputRefs: []string{}}}}
	schemas := plannerBoundSchemas(t, view)
	if schemas["inspect_inputs"] != nil || schemas["propose_plan"] == nil || schemas["get_task_context"] == nil || schemas["ask_user"] == nil {
		t.Fatal("empty selection hid independent tools or advertised snapshot inspection")
	}
	for _, role := range []string{"recon", "fuzzer", "triage"} {
		if plannerBoundAccepts(t, schemas["propose_plan"], plannerBoundIssuedPlanArguments(view.Document.Task.ID, constraints, role, []any{map[string]any{"kind": "snapshot", "id": uuid.NewString()}})) {
			t.Fatal("empty input binding fell back to an unrestricted snapshot source", role)
		}
		if plannerBoundAccepts(t, schemas["propose_plan"], plannerBoundIssuedPlanArguments(view.Document.Task.ID, constraints, role, []any{map[string]any{"kind": "step_result", "step_id": plannerStepID(view.Document.Task.ID, 1)}})) != (role != "recon") {
			t.Fatal("empty selection changed the role's independent result grammar", role)
		}
	}
	view.Document.Task.ConstraintsRef = ""
	schemas = plannerBoundSchemas(t, view)
	if schemas["propose_plan"] != nil || schemas["get_task_context"] == nil || schemas["ask_user"] == nil {
		t.Fatal("missing constraints advertised an unbound proposal or hid clarification tools")
	}
	view.Document.Task.State, view.Document.Task.StartedAt = contract.Running, time.Now()
	view.Document.Task.ConstraintsRef, view.Document.Task.ApprovedConstraintsRef = constraints, ""
	schemas = plannerBoundSchemas(t, view)
	if schemas["propose_plan"] != nil {
		t.Fatal("missing post-Start approval fell back to the previous plan constraints")
	}
}

func TestPlannerBoundSchemasMaxSelectedInputsFitNativeAdmission(t *testing.T) {
	refs := make([]string, 64)
	for i := range refs {
		refs[i] = uuid.NewString()
	}
	view := &contract.View{Document: contract.Document{Task: contract.Task{ID: uuid.NewString(), State: contract.Planning, ConstraintsRef: uuid.NewString(), InputRefs: refs}}}
	tools := (&Planner{}).phaseToolsPrepared(view.Document.Task.ID, uuid.NewString(), uuid.NewString(), view, nil)
	calls := 0
	result, err := plannersdk.RunInteraction(context.Background(), plannersdk.RunRequest{Mode: plannersdk.ModePlanning, ModelIdentity: "openai/fixture", ContextTokens: 32768, OutputTokens: 1024, MaxSteps: 1, Input: `{}`, Tools: tools,
		Authorize: func(context.Context, string) error { t.Error("finish must not authorize a host effect"); return nil },
		Boundary:  func(context.Context) (string, func() error, error) { return `{}`, func() error { return nil }, nil },
		Caller: factoryCaller(func(_ context.Context, request spark.ChatRequest) (*spark.ChatResponse, error) {
			calls++
			total := 0
			for _, descriptor := range request.Tools {
				total += len(descriptor.InputSchema)
				if len(descriptor.InputSchema) > 32<<10 {
					t.Error("one bound schema exceeded the existing parser byte cap")
				}
				if descriptor.Name == "propose_plan" {
					for _, id := range []string{refs[0], refs[63]} {
						if !plannerBoundAccepts(t, descriptor.InputSchema, plannerBoundIssuedPlanArguments(view.Document.Task.ID, view.Document.Task.ConstraintsRef, "recon", []any{map[string]any{"kind": "snapshot", "id": id}})) {
							t.Error("max-size bound schema omitted a selected reference")
						}
					}
				}
			}
			if total > 128<<10 {
				t.Error("bound descriptors exceeded the existing aggregate schema cap")
			}
			return plannerFinish(t, "The complete selected domain is bounded and available"), nil
		})})
	if err != nil || result.Outcome != plannersdk.OutcomeFinished || calls != 1 {
		t.Fatal("maximum supported input selection failed actual native tool-set admission", result, err, calls)
	}
}

func TestPlannerNativeBoundReferencesRejectBeforeAcknowledgementAndAuthorization(t *testing.T) {
	for _, kind := range []string{"unselected_plan_source", "different_constraints", "unselected_inspection"} {
		t.Run(kind, func(t *testing.T) {
			selected, outside, constraints := uuid.NewString(), uuid.NewString(), uuid.NewString()
			view := &contract.View{Document: contract.Document{Task: contract.Task{ID: uuid.NewString(), State: contract.Planning, ConstraintsRef: constraints, InputRefs: []string{selected}}}}
			tools := (&Planner{}).phaseToolsPrepared(view.Document.Task.ID, uuid.NewString(), uuid.NewString(), view, nil)
			calls, acknowledgements, authorizations := 0, 0, 0
			_, err := plannersdk.RunInteraction(context.Background(), plannersdk.RunRequest{Mode: plannersdk.ModePlanning, ModelIdentity: "openai/fixture", ContextTokens: 32768, OutputTokens: 1024, MaxSteps: 2, Input: `{}`, Tools: tools,
				Authorize: func(context.Context, string) error { authorizations++; return nil },
				Boundary: func(context.Context) (string, func() error, error) {
					return `{}`, func() error { acknowledgements++; return nil }, nil
				},
				Caller: factoryCaller(func(_ context.Context, request spark.ChatRequest) (*spark.ChatResponse, error) {
					calls++
					name := "propose_plan"
					var args any = plannerBoundIssuedPlanArguments(view.Document.Task.ID, constraints, "recon", []any{map[string]any{"kind": "snapshot", "id": selected}})
					switch kind {
					case "unselected_plan_source":
						args = plannerBoundIssuedPlanArguments(view.Document.Task.ID, constraints, "recon", []any{map[string]any{"kind": "snapshot", "id": outside}})
					case "different_constraints":
						args.(map[string]any)["constraints_ref"] = outside
					case "unselected_inspection":
						name, args = "inspect_inputs", map[string]any{"snapshot_id": outside, "view": "inventory", "offset": 0, "limit": 16}
					}
					found := false
					for _, descriptor := range request.Tools {
						if descriptor.Name == name {
							found = true
							if plannerBoundAccepts(t, descriptor.InputSchema, args) {
								t.Error("native request advertised a reference outside its trusted binding")
							}
						}
					}
					if !found {
						t.Error("the selected-input tool was absent")
					}
					return plannerResponse(t, name, args), nil
				})})
			if !errors.Is(err, contract.ErrInvalid) || calls != 1 || acknowledgements != 0 || authorizations != 0 {
				t.Fatal("unbound reference crossed native admission into acknowledgement or host effects", err, calls, acknowledgements, authorizations)
			}
		})
	}
}

func TestPlannerNativeBoundMultiInputPlansPrepareWithoutExecution(t *testing.T) {
	for _, chosen := range []string{"A1", "A2", "A1_and_A2"} {
		t.Run(chosen, func(t *testing.T) {
			var f fixture
			var selected []string
			var calls atomic.Int32
			f, planner, childCalls, first := plannerRuntimeFixture(t, factoryCaller(func(_ context.Context, request spark.ChatRequest) (*spark.ChatResponse, error) {
				calls.Add(1)
				refs := selected
				switch chosen {
				case "A1":
					refs = refs[:1]
				case "A2":
					refs = refs[1:]
				}
				sources := make([]any, 0, len(refs))
				for _, id := range refs {
					sources = append(sources, map[string]any{"kind": "snapshot", "id": id})
				}
				args := plannerBoundIssuedPlanArguments(f.id, f.constraints, "recon", sources)
				return plannerResponse(t, "propose_plan", args), nil
			}))
			snapshot, err := f.service.GetSnapshot(context.Background(), f.id, first)
			if err != nil {
				t.Fatal(err)
			}
			snapshot.ID, snapshot.SHA256 = uuid.NewString(), ""
			if err := f.service.PutSnapshot(context.Background(), *snapshot); err != nil {
				t.Fatal(err)
			}
			selected = []string{first, snapshot.ID}
			if _, err := f.service.SelectInputs(context.Background(), SelectInputsRequest{Command: f.cmd("bound-two-inputs"), InputRefs: selected, ConstraintsRef: f.constraints}); err != nil {
				t.Fatal(err)
			}
			if _, err := f.service.AddMessage(context.Background(), MessageRequest{Command: f.cmd("bound-guidance"), Text: "Prepare only from the selected immutable inputs"}); err != nil {
				t.Fatal(err)
			}
			observed, err := planner.Run(context.Background(), PlannerRequest{TaskID: f.id, Key: "bound-multi-input-plan"})
			view, readErr := f.service.Get(context.Background(), f.id)
			if err != nil || readErr != nil || observed.Status != "completed" || observed.Failure != nil || calls.Load() != 1 || childCalls.Load() != 0 ||
				view.Document.Task.State != contract.Ready || view.Document.Task.PlanVersion != 1 || !view.Document.Task.StartedAt.IsZero() || len(view.Document.Delegations) != 0 ||
				view.Document.PlannerTurns[observed.TurnID].PreparedPlanVersion != 1 || !view.Document.Messages[0].Applied || !reflect.DeepEqual(view.Document.Task.InputRefs, selected) {
				t.Fatal("bound schema broke the accepted multi-input planning flow", observed, err, readErr, calls.Load(), childCalls.Load())
			}
		})
	}
}
