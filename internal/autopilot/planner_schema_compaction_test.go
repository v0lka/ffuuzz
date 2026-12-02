package autopilot

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
	"github.com/google/uuid"
	spark "github.com/v0lka/sp4rk/llm"
)

// Keep the old annotation independently of the live canonical constant so this
// test can detect an actual change in admission when the annotation is removed.
const legacyPlannerCanonicalIDWithFormat = `{"type":"string","format":"uuid","pattern":"^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$"}`

func TestPlannerCanonicalPatternPreservesUUIDAdmissionWithoutFormat(t *testing.T) {
	issued := []string{uuid.NewString(), uuid.NewString()}
	poolJSON, _ := json.Marshal(issued)
	oldBound := strings.TrimSuffix(legacyPlannerCanonicalIDWithFormat, "}") + `,"enum":` + string(poolJSON) + `}`
	newIssued := plannerIssuedIDSchema(issued)
	oldIssued := strings.TrimSuffix(newIssued, "}") + `,"format":"uuid"}`
	for _, pair := range []struct{ name, old, current string }{
		{"canonical", legacyPlannerCanonicalIDWithFormat, plannerCanonicalIDSchema},
		{"selected", oldBound, plannerBoundIDSchema(issued)},
		{"issued", oldIssued, newIssued},
	} {
		t.Run(pair.name, func(t *testing.T) {
			candidates := []any{issued[0], issued[1], uuid.NewString(), "00000000-0000-0000-0000-000000000000", "ffffffff-ffff-ffff-ffff-ffffffffffff", "12345678-1234-0234-0234-123456789abc", "12345678-1234-f234-f234-123456789abc", "", "recon-1", "12345678_1234_4234_8234_123456789abc", strings.ToUpper(issued[0]), strings.ReplaceAll(issued[0], "-", ""), "{" + issued[0] + "}", "urn:uuid:" + issued[0], issued[0] + "\n", "\n" + issued[0], issued[0] + "x", strings.Repeat("0", 36), "12345678-1234-4234-8234-123456789abg", "１２３４５６７８-1234-4234-8234-123456789abc", nil, true, 7, []any{issued[0]}, map[string]any{"id": issued[0]}}
			for _, provider := range []bool{false, true} {
				oldRaw, newRaw := plannerWireScalarSchema(pair.old), plannerWireScalarSchema(pair.current)
				if provider {
					oldRaw, newRaw = spark.SanitizeSchemaForOpenAINonStrict(oldRaw), spark.SanitizeSchemaForOpenAINonStrict(newRaw)
				}
				oldSchema, _, err := roles.CompileToolSchema(oldRaw)
				if err != nil {
					t.Fatal(err)
				}
				newSchema, _, err := roles.CompileToolSchema(newRaw)
				if err != nil {
					t.Fatal(err)
				}
				for _, candidate := range candidates {
					value, err := roles.ParseToolJSON(factoryJSON(t, map[string]any{"id": candidate}))
					if err != nil {
						t.Fatal(err)
					}
					oldValid, newValid := oldSchema.Validate(value) == nil, newSchema.Validate(value) == nil
					if oldValid != newValid {
						t.Fatal("UUID annotation removal changed canonical or finite identity admission", provider, candidate, oldValid, newValid)
					}
					if candidate == issued[0] && !newValid {
						t.Fatal("valid selected/issued identity control was rejected")
					}
				}
			}
		})
	}
}

// JSON Schema equivalence and identical template text are insufficient here:
// llama.cpp's native schema parser selects oneOf before sibling constraints.
// Every selected branch must therefore carry the full generation contract.
func TestPlannerNativeStepUnionBranchesAreSelfContained(t *testing.T) {
	view := &contract.View{Document: contract.Document{Task: contract.Task{ID: uuid.NewString(), State: contract.Planning, InputRefs: []string{uuid.NewString()}, ConstraintsRef: uuid.NewString()}}}
	bound := plannerBoundSchemas(t, view)["propose_plan"]
	for _, raw := range []json.RawMessage{bound, spark.SanitizeSchemaForOpenAINonStrict(bound)} {
		var tree map[string]any
		if err := json.Unmarshal(raw, &tree); err != nil {
			t.Fatal(err)
		}
		union := tree["properties"].(map[string]any)["steps"].(map[string]any)["items"].(map[string]any)
		if len(union) != 1 || union["oneOf"] == nil {
			t.Fatal("step constraints must not depend on siblings ignored by native union parsers")
		}
		branches := union["oneOf"].([]any)
		if len(branches) != 3 {
			t.Fatal("native step union lost a complete role branch")
		}
		for _, value := range branches {
			branch := value.(map[string]any)
			properties := branch["properties"].(map[string]any)
			required := branch["required"].([]any)
			if branch["type"] != "object" || branch["additionalProperties"] != false || len(properties) != 6 || len(required) != 6 {
				t.Fatal("native step branch is not a complete closed object")
			}
			for name, kind := range map[string]string{"id": "string", "role": "string", "objective": "string", "input": "object", "depends_on": "array", "required": "boolean"} {
				property := properties[name].(map[string]any)
				if property["type"] != kind {
					t.Fatal("native step branch relies on an unconstrained shared field", name)
				}
				found := false
				for _, field := range required {
					found = found || field == name
				}
				if !found {
					t.Fatal("native branch does not require every step field", name)
				}
			}
			id := properties["id"].(map[string]any)
			pattern, err := regexp.Compile(id["pattern"].(string))
			if err != nil || id["minLength"] != float64(36) || id["maxLength"] != float64(36) || pattern.MatchString(uuid.NewString()) {
				t.Fatal("native branch lost the finite issued step identity restriction", err)
			}
			for _, issued := range bindPlannerSteps(view).IDs {
				if !pattern.MatchString(issued) {
					t.Fatal("native branch lost an issued step identity")
				}
			}
			input := properties["input"].(map[string]any)
			objective := properties["objective"].(map[string]any)
			dependencies := properties["depends_on"].(map[string]any)
			if input["additionalProperties"] != false || input["properties"].(map[string]any)["input_sources"] == nil || len(input["required"].([]any)) != 1 || objective["minLength"] != float64(1) || objective["maxLength"] != float64(4096) || dependencies["maxItems"] != float64(32) || dependencies["uniqueItems"] != true || dependencies["items"].(map[string]any)["pattern"] == nil {
				t.Fatal("native branch lost input, objective or dependency constraints")
			}
		}
	}
}

// Retain the complete-branch grammar as an independent oracle for changes to
// bound schemas, both locally and after the SDK prepares the provider schema.
const legacyPlannerStepPrefix = `{"type":"object","properties":{"id":` + plannerCanonicalIDSchema + `,"role":`
const legacyPlannerStepInput = `,"objective":{"type":"string","minLength":1,"maxLength":4096},"input":`
const legacyPlannerStepBodySuffix = `,"depends_on":{"type":"array","maxItems":32,"uniqueItems":true,"items":` + plannerCanonicalIDSchema + `},"required":{"type":"boolean"}},"required":["id","role","objective","input","depends_on","required"],"additionalProperties":false`
const legacyPlannerStepSuffix = legacyPlannerStepBodySuffix + `}`
const legacyPlannerPlanSchema = `{"type":"object","properties":{"version":{"type":"integer","minimum":1,"maximum":4},"constraints_ref":` + plannerCanonicalIDSchema + `,"steps":{"type":"array","minItems":1,"maxItems":32,"items":{"oneOf":[` + legacyPlannerStepPrefix + `{"type":"string","enum":["recon"]}` + legacyPlannerStepInput + plannerReconInputSchema + legacyPlannerStepSuffix + `,` + legacyPlannerStepPrefix + `{"type":"string","enum":["triage"]}` + legacyPlannerStepInput + plannerTriageInputSchema + legacyPlannerStepSuffix + `,` + legacyPlannerStepPrefix + `{"type":"string","enum":["fuzzer"]}` + legacyPlannerStepInput + plannerFuzzerInputSchema + legacyPlannerStepSuffix + `,` + legacyPlannerStepPrefix + `{"type":"string","enum":["reporter"]}` + legacyPlannerStepInput + plannerReporterInputSchema + legacyPlannerStepSuffix + `]}}},"required":["version","constraints_ref","steps"],"additionalProperties":false}`

func TestPlannerStepSchemaMatchesCompleteBranches(t *testing.T) {
	for _, selectedCount := range []int{-1, 0, 1, 64} {
		t.Run(fmt.Sprintf("selected_%d", selectedCount), func(t *testing.T) {
			taskID, constraints := uuid.NewString(), uuid.NewString()
			refs := []string{}
			for range max(selectedCount, 0) {
				refs = append(refs, uuid.NewString())
			}
			legacy, compact := legacyPlannerPlanSchema, plannerPlanSchema
			ids := []string{uuid.NewString()}
			if selectedCount >= 0 {
				items := plannerResultSourceSchema
				if len(refs) > 0 {
					snapshot := strings.Replace(plannerSnapshotSourceSchema, plannerCanonicalIDSchema, plannerBoundIDSchema(refs), 1)
					items = `{"oneOf":[` + snapshot + `,` + plannerResultSourceSchema + `]}`
				}
				sources := `{"type":"array","minItems":1,"maxItems":64,"uniqueItems":true,"items":` + items + `}`
				legacy = strings.ReplaceAll(legacy, plannerSourcesSchema, sources)
				legacy = strings.ReplaceAll(legacy, plannerReconSourcesSchema, strings.TrimSuffix(sources, "}")+`,"contains":`+plannerSnapshotSourceSchema+`}`)
				legacy = strings.Replace(legacy, `"constraints_ref":`+plannerCanonicalIDSchema, `"constraints_ref":`+plannerBoundIDSchema([]string{constraints}), 1)
				view := &contract.View{Document: contract.Document{Task: contract.Task{ID: taskID, State: contract.Planning, InputRefs: refs, ConstraintsRef: constraints}}}
				ids = bindPlannerSteps(view).IDs
				legacy = strings.ReplaceAll(legacy, `"properties":{"id":`+plannerCanonicalIDSchema, `"properties":{"id":`+plannerIssuedIDSchema(ids))
				compact = strings.ReplaceAll(plannerBoundPlanSchema(refs, constraints), plannerStepIDField, `"id":`+plannerIssuedIDSchema(ids)+`,"objective":`)
			}
			for _, provider := range []bool{false, true} {
				t.Run(fmt.Sprintf("provider_%t", provider), func(t *testing.T) {
					oldRaw, newRaw := json.RawMessage(legacy), json.RawMessage(compact)
					if provider {
						oldRaw, newRaw = spark.SanitizeSchemaForOpenAINonStrict(oldRaw), spark.SanitizeSchemaForOpenAINonStrict(newRaw)
					}
					oldSchema, _, err := roles.CompileToolSchema(oldRaw)
					if err != nil {
						t.Fatal("legacy schema", err)
					}
					newSchema, _, err := roles.CompileToolSchema(newRaw)
					if err != nil {
						t.Fatal("compact schema", err)
					}
					check := func(name string, args map[string]any, want bool) {
						t.Helper()
						value, err := roles.ParseToolJSON(factoryJSON(t, args))
						if err != nil {
							t.Fatal(name, err)
						}
						oldValid, newValid := oldSchema.Validate(value) == nil, newSchema.Validate(value) == nil
						if oldValid != want || newValid != oldValid {
							t.Fatalf("%s: expected=%t legacy=%t compact=%t", name, want, oldValid, newValid)
						}
					}
					for _, role := range []string{"recon", "triage", "fuzzer", "reporter"} {
						source := map[string]any{"kind": "snapshot", "id": uuid.NewString()}
						if role == "triage" {
							source = map[string]any{"kind": "step_result", "step_id": ids[0]}
						} else if role != "reporter" && selectedCount >= 0 {
							if len(refs) == 0 {
								source = map[string]any{"kind": "step_result", "step_id": ids[0]}
							} else {
								source["id"] = refs[0]
							}
						}
						base := plannerBoundPlanArguments(constraints, role, []any{source})
						base["steps"].([]map[string]any)[0]["id"] = ids[0]
						check(role+"/control", base, role != "recon" || selectedCount != 0)
						if role == "recon" && selectedCount == 0 {
							continue // Recon cannot execute without a selected snapshot.
						}
						mutate := func(name string, want bool, edit func(map[string]any, map[string]any)) {
							args := copyJSON(base)
							step := args["steps"].([]any)[0].(map[string]any)
							edit(args, step)
							check(role+"/"+name, args, want)
						}
						for _, field := range []string{"id", "role", "objective", "input", "depends_on", "required"} {
							mutate("missing_"+field, false, func(_ map[string]any, step map[string]any) { delete(step, field) })
							mutate("null_"+field, false, func(_ map[string]any, step map[string]any) { step[field] = nil })
						}
						for _, completion := range []any{"run_started", "run_terminal", "other", "", nil} {
							mutate("completion_"+string(factoryJSON(t, completion)), role == "fuzzer" && (completion == "run_started" || completion == "run_terminal"), func(_ map[string]any, step map[string]any) {
								step["input"].(map[string]any)["completion_condition"] = completion
							})
						}
						for _, size := range []int{0, 1, 4096, 4097} {
							mutate(fmt.Sprintf("objective_%d", size), size > 0 && size <= 4096, func(_ map[string]any, step map[string]any) { step["objective"] = strings.Repeat("x", size) })
						}
						for _, field := range []string{"id", "objective", "required", "depends_on", "input"} {
							mutate("wrong_type_"+field, false, func(_ map[string]any, step map[string]any) { step[field] = 7 })
						}
						for _, target := range []string{"root", "step", "input", "source"} {
							mutate("unknown_"+target, false, func(args, step map[string]any) {
								object := args
								if target != "root" {
									object = step
								}
								if target == "input" || target == "source" {
									object = step["input"].(map[string]any)
								}
								if target == "source" {
									object = object["input_sources"].([]any)[0].(map[string]any)
								}
								object["unknown"] = true
							})
						}
						mutate("duplicate_source", false, func(_ map[string]any, step map[string]any) {
							step["input"].(map[string]any)["input_sources"] = []any{source, source}
						})
						mutate("empty_sources", false, func(_ map[string]any, step map[string]any) {
							step["input"].(map[string]any)["input_sources"] = []any{}
						})
						for _, count := range []int{32, 33} {
							mutate(fmt.Sprintf("dependencies_%d", count), count == 32, func(_ map[string]any, step map[string]any) {
								dependencies := make([]string, count)
								for index := range dependencies {
									dependencies[index] = uuid.NewString()
								}
								step["depends_on"] = dependencies
							})
						}
						mutate("duplicate_dependency", false, func(_ map[string]any, step map[string]any) { step["depends_on"] = []string{ids[0], ids[0]} })
						for _, count := range []int{0, 32, 33} {
							mutate(fmt.Sprintf("steps_%d", count), count > 0 && count <= 32, func(args, step map[string]any) {
								steps := make([]any, count)
								for index := range steps {
									steps[index] = step
								}
								args["steps"] = steps
							})
						}
						mutate("foreign_step_id", selectedCount < 0, func(_ map[string]any, step map[string]any) { step["id"] = uuid.NewString() })
						mutate("foreign_constraints", selectedCount < 0, func(args, _ map[string]any) { args["constraints_ref"] = uuid.NewString() })
						mutate("step_label", false, func(_ map[string]any, step map[string]any) { step["id"] = "recon-1" })
						mutate("unknown_role", false, func(_ map[string]any, step map[string]any) { step["role"] = "planner" })
						mutate("result_source", role == "fuzzer" || role == "triage", func(_ map[string]any, step map[string]any) {
							step["input"].(map[string]any)["input_sources"] = []any{map[string]any{"kind": "step_result", "step_id": ids[0]}}
						})
					}
					if selectedCount >= 0 {
						saved := spark.EstimateToolDefinitions([]spark.ToolDefinition{{Name: "propose_plan", InputSchema: oldRaw}}) - spark.EstimateToolDefinitions([]spark.ToolDefinition{{Name: "propose_plan", InputSchema: newRaw}})
						t.Logf("bound schema bytes before=%d after=%d saved_estimated_tokens=%d", len(oldRaw), len(newRaw), saved)
					}
				})
			}
		})
	}
}
