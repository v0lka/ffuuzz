package autopilot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
	"github.com/google/uuid"
	spark "github.com/v0lka/sp4rk/llm"
)

// Capture the real first native request, rather than estimating tool schemas
// alone. This is synthetic, in-memory and performs no provider/network call.
func TestPlannerNativeFirstRequestContextFootprint(t *testing.T) {
	const goal = "Inspect the selected saved HTTP recording and report its usable coverage and missing inputs. This is a read-only task with no target traffic. Propose exactly one required Recon step using the selected snapshot. The application will prepare the Reporter step after Recon finishes. After user Start, delegate the accepted steps and use their saved results. Do not add Fuzzer or Triage steps. Keep HTTP and reproduction disabled."
	for _, window := range []int{8192, 32768} {
		for _, started := range []bool{false, true} {
			t.Run(fmt.Sprintf("window_%d_started_%t", window, started), func(t *testing.T) {
				captured := make(chan spark.ChatRequest, 12)
				var selected string
				f, planner, children, snapshot := plannerRuntimeFixture(t, factoryCaller(func(_ context.Context, request spark.ChatRequest) (*spark.ChatResponse, error) {
					captured <- request
					if len(captured) == 1 {
						return plannerResponse(t, "inspect_inputs", map[string]any{"snapshot_id": selected, "view": "inventory", "offset": 0, "limit": 16}), nil
					}
					return plannerFinish(t, "Synthetic first-request footprint captured."), nil
				}))
				selected = snapshot
				if _, err := f.service.ReviseGoal(context.Background(), ReviseGoalRequest{Command: f.cmd("footprint-goal"), Goal: goal, Reason: "A realistic saved-metadata goal for bounded context acceptance"}); err != nil {
					t.Fatal(err)
				}
				if started {
					if _, err := f.service.PutPlan(context.Background(), PutPlanRequest{Command: f.cmd("footprint-plan"), Plan: contract.Plan{Version: 1, ConstraintsRef: f.constraints, Steps: f.steps}}); err != nil {
						t.Fatal(err)
					}
					if _, err := f.service.Start(context.Background(), StartRequest{Command: f.cmd("footprint-start"), PlanVersion: 1, ConstraintsRef: f.constraints}); err != nil {
						t.Fatal(err)
					}
				}
				planner.options.ContextTokens = window
				model := planner.model
				planner.model = func(ctx context.Context, taskID string, contextTokens int) (RoleModel, error) {
					resolved, err := model(ctx, taskID, contextTokens)
					resolved.OutputTokens = 2048
					return resolved, err
				}
				observation, err := planner.Run(context.Background(), PlannerRequest{TaskID: f.id, Key: "native-context-footprint"})
				if err != nil || observation.Status != "completed" || len(captured) != 2 || children.Load() != 0 {
					t.Fatal("native first-request capture failed", observation.Status, err, len(captured))
				}
				for call := 1; len(captured) > 0; call++ {
					request := <-captured
					messages := spark.NewSimpleTokenCounter().CountMessages(request.Messages)
					tools := spark.EstimateToolDefinitions(request.Tools)
					if request.MaxTokens != 2048 || messages == 0 || tools == 0 || len(goal) < 423 {
						t.Fatal("native request omitted the realistic goal, output, messages or tools")
					}
					schemaBytes := 0
					for _, tool := range request.Tools {
						schemaBytes += len(spark.SanitizeSchemaForOpenAINonStrict(tool.InputSchema))
					}
					total, guard := messages+tools+request.MaxTokens, window*9/10
					t.Logf("native context=%d started=%t call=%d goal_bytes=%d messages=%d tools=%d sanitized_schema_bytes=%d output=%d total=%d guard=%d", window, started, call, len(goal), messages, tools, schemaBytes, request.MaxTokens, total, guard)
					if total > guard {
						t.Fatal("native initial or paged request exceeds the unchanged configured context guard", total, guard)
					}
				}
			})
		}
	}
}

func TestPlannerCanonicalCrossReferencesRequireDeclaredDependencyGraph(t *testing.T) {
	for _, kind := range []string{"foreign_dependency", "unused_issued_dependency", "foreign_result", "unused_issued_result", "result_without_dependency", "cycle"} {
		t.Run(kind, func(t *testing.T) {
			f, _, children, selected := plannerRuntimeFixture(t, factoryCaller(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
				t.Error("plan admission must not invoke a model")
				return nil, contract.ErrInvalid
			}))
			producer := f.steps[0]
			consumer := contract.Step{ID: plannerStepID(f.id, 1), Role: "fuzzer", Objective: "Use only the declared dependency result", Required: true,
				Input: factoryJSON(t, PlanStepInput{InputSources: []InputBinding{{Kind: "step_result", StepID: producer.ID}}}), DependsOn: []string{producer.ID}}
			valid := contract.Plan{Version: 1, ConstraintsRef: f.constraints, Steps: []contract.Step{producer, consumer}}
			bad := copyJSON(valid)
			want := contract.ErrInvalid
			switch kind {
			case "foreign_dependency":
				bad.Steps[1].DependsOn = []string{uuid.NewString()}
			case "unused_issued_dependency":
				bad.Steps[1].DependsOn = []string{plannerStepID(f.id, 2)}
			case "foreign_result", "unused_issued_result":
				ref := uuid.NewString()
				if kind == "unused_issued_result" {
					ref = plannerStepID(f.id, 2)
				}
				bad.Steps[1].Input = factoryJSON(t, PlanStepInput{InputSources: []InputBinding{{Kind: "step_result", StepID: ref}}})
				want = contract.ErrPermission
			case "result_without_dependency":
				bad.Steps[1].DependsOn = []string{}
				want = contract.ErrPermission
			case "cycle":
				bad.Steps[0].DependsOn = []string{consumer.ID}
			}
			before, err := f.service.Get(context.Background(), f.id)
			if err != nil {
				t.Fatal(err)
			}
			schema := plannerBoundSchemas(t, before)["propose_plan"]
			badWire := plannerPlanArguments(fixture{constraints: bad.ConstraintsRef, steps: bad.Steps})
			validWire := plannerPlanArguments(fixture{constraints: valid.ConstraintsRef, steps: valid.Steps})
			for _, raw := range []json.RawMessage{schema, spark.SanitizeSchemaForOpenAINonStrict(schema)} {
				if !plannerBoundAccepts(t, raw, badWire) || !plannerBoundAccepts(t, raw, validWire) {
					t.Fatal("wire schema did not retain canonical reference grammar")
				}
			}
			if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("invalid-crossref"), Plan: bad}); !errors.Is(err, want) {
				t.Fatal("canonical cross-reference bypassed exact plan graph admission", kind, err)
			}
			after, err := f.service.Get(context.Background(), f.id)
			if err != nil || !reflect.DeepEqual(before.Document, after.Document) || children.Load() != 0 {
				t.Fatal("invalid cross-reference committed a plan, usage or child effect", err)
			}
			if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("valid-crossref"), Plan: valid}); err != nil {
				t.Fatal("corrected declared dependency graph was denied", err)
			}
			after, err = f.service.Get(context.Background(), f.id)
			if err != nil || after.Document.Task.State != contract.Ready || !after.Document.Task.StartedAt.IsZero() || len(after.Document.Plans) != 1 || len(after.Document.Delegations) != 0 || children.Load() != 0 || !reflect.DeepEqual(after.Document.Task.InputRefs, []string{selected}) {
				t.Fatal("corrected graph changed Start or selected-input authority", err)
			}
		})
	}
}

func TestPlannerIssuedPatternMatchesLegacyFiniteEnumExactly(t *testing.T) {
	taskID := uuid.NewString()
	all := make([]string, contract.MaxSteps)
	for index := range all {
		all[index] = plannerStepID(taskID, index)
	}
	for _, count := range []int{0, 1, contract.MaxSteps} {
		refs := append([]string{}, all[:count]...)
		// Invalid host data must not introduce regex syntax or an accepted
		// noncanonical identity. Duplicates keep the same finite language.
		refs = append(refs, "recon-1", "11111111.1111.4111.8111.111111111111")
		if count > 0 {
			refs = append(refs, refs[0])
		}
		legacy := plannerWireScalarSchema(plannerBoundIDSchema(refs))
		compact := plannerWireScalarSchema(plannerIssuedIDSchema(refs))
		legacySchema, _, err := roles.CompileToolSchema(legacy)
		if err != nil {
			t.Fatal(err)
		}
		for _, schemaJSON := range []json.RawMessage{compact, spark.SanitizeSchemaForOpenAINonStrict(compact)} {
			compactSchema, _, err := roles.CompileToolSchema(schemaJSON)
			if err != nil {
				t.Fatal("finite pattern did not survive compiled SDK schema admission", err)
			}
			candidates := []any{uuid.NewString(), "recon-1", "", strings.ToUpper(all[0]), strings.ReplaceAll(all[0], "-", ""), all[0] + "\n", "\n" + all[0], all[0] + "x", ".*", "11111111.1111.4111.8111.111111111111", nil, 16, []string{all[0]}}
			for _, id := range all {
				candidates = append(candidates, id)
			}
			for _, candidate := range candidates {
				value, parseErr := roles.ParseToolJSON(factoryJSON(t, map[string]any{"id": candidate}))
				if parseErr != nil {
					t.Fatal(parseErr)
				}
				oldValid, newValid := legacySchema.Validate(value) == nil, compactSchema.Validate(value) == nil
				if oldValid != newValid {
					t.Fatal("compact pattern changed the finite canonical UUID language", count, candidate, oldValid, newValid)
				}
			}
		}
	}
}

func TestPlannerIssuedWirePatternPreservesAllGraphChoicesAndBounds(t *testing.T) {
	refs := make([]string, 64)
	for index := range refs {
		refs[index] = uuid.NewString()
	}
	view := &contract.View{Document: contract.Document{Task: contract.Task{ID: uuid.NewString(), State: contract.Planning, InputRefs: refs, ConstraintsRef: uuid.NewString()}}}
	bound := plannerBoundSchemas(t, view)["propose_plan"]
	ids := bindPlannerSteps(view).IDs
	for _, raw := range []json.RawMessage{bound, spark.SanitizeSchemaForOpenAINonStrict(bound)} {
		var tree map[string]any
		if json.Unmarshal(raw, &tree) != nil || len(raw) > 32<<10 {
			t.Fatal("bound wire schema exceeded the existing schema limit")
		}
		var canonical map[string]any
		if json.Unmarshal([]byte(plannerCanonicalIDSchema), &canonical) != nil {
			t.Fatal("canonical identity contract is invalid")
		}
		patterns := 0
		var restoreEnums func(any)
		restoreEnums = func(node any) {
			switch value := node.(type) {
			case map[string]any:
				if value["minLength"] == float64(36) && value["maxLength"] == float64(36) {
					patterns++
					if value["enum"] != nil || value["type"] != "string" || value["pattern"] == nil {
						t.Fatal("compact issued identity lost canonical finite validation")
					}
					delete(value, "minLength")
					delete(value, "maxLength")
					value["pattern"], value["enum"] = canonical["pattern"], ids
				}
				for _, child := range value {
					restoreEnums(child)
				}
			case []any:
				for _, child := range value {
					restoreEnums(child)
				}
			}
		}
		restoreEnums(tree)
		legacy := factoryJSON(t, tree)
		if patterns != 3 || len(raw) >= len(legacy) {
			t.Fatal("issued choices were not compacted at exactly the three analysis step creation fields", patterns, len(raw), len(legacy))
		}
		oldSchema, _, err := roles.CompileToolSchema(legacy)
		if err != nil {
			t.Fatal(err)
		}
		newSchema, _, err := roles.CompileToolSchema(raw)
		if err != nil {
			t.Fatal(err)
		}
		for _, id := range ids {
			for _, dependency := range []string{ids[0], ids[len(ids)-1], uuid.NewString()} {
				args := plannerBoundIssuedPlanArguments(view.Document.Task.ID, view.Document.Task.ConstraintsRef, "recon", []any{map[string]any{"kind": "snapshot", "id": view.Document.Task.InputRefs[0]}, map[string]any{"kind": "step_result", "step_id": dependency}})
				step := args["steps"].([]map[string]any)[0]
				step["id"], step["depends_on"] = id, []string{dependency}
				value, parseErr := roles.ParseToolJSON(factoryJSON(t, args))
				if parseErr != nil || (oldSchema.Validate(value) == nil) != (newSchema.Validate(value) == nil) {
					t.Fatal("compact graph schema changed issued or unissued reference admission")
				}
				if newSchema.Validate(value) != nil {
					t.Fatal("issued control with a selected snapshot was not admitted")
				}
			}
		}
		t.Logf("propose schema bytes compact=%d repeated-enum=%d; four step creation ID unions removed", len(raw), len(legacy))
	}
}

func plannerWireScalarSchema(scalar string) json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"id":` + scalar + `},"required":["id"],"additionalProperties":false}`)
}
