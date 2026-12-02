package cli

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"ffuuzz/internal/autopilot/contract"
)

// Closed relation categories only: no IDs, objectives, source bytes or model prose.
func autopilotLivePlanGraph(raw string) (int, []string, []string) {
	roles, issues := []string{}, []string{}
	var plan contract.Plan
	if len(raw) > 32<<10 || json.Unmarshal([]byte(raw), &plan) != nil {
		return 0, roles, []string{"plan_unreadable"}
	}
	if len(plan.Steps) > 32 {
		return 33, roles, []string{"step_limit"}
	}
	byID := map[string]contract.Step{}
	add := func(code string) {
		if !slices.Contains(issues, code) {
			issues = append(issues, code)
		}
	}
	for _, step := range plan.Steps {
		role := step.Role
		switch role {
		case "recon", "fuzzer", "triage", "reporter":
		default:
			role = "unknown"
		}
		roles = append(roles, role)
		if _, ok := byID[step.ID]; ok {
			add("duplicate_step_id")
		}
		byID[step.ID] = step
	}
	states := map[string]int{}
	var visit func(string)
	visit = func(id string) {
		if states[id] == 1 {
			add("dependency_cycle")
			return
		}
		if states[id] == 2 {
			return
		}
		states[id] = 1
		step := byID[id]
		if len(step.DependsOn) > 32 {
			add("dependency_limit")
			return
		}
		for _, dep := range step.DependsOn {
			if _, ok := byID[dep]; !ok {
				add("dependency_undeclared")
			} else {
				visit(dep)
			}
		}
		states[id] = 2
	}
	for _, step := range plan.Steps {
		visit(step.ID)
		var input contract.PlanStepInput
		if json.Unmarshal(step.Input, &input) != nil || len(input.InputSources) > 64 {
			add("input_unreadable")
			continue
		}
		for _, source := range input.InputSources {
			if source.Kind != "step_result" {
				continue
			}
			producer, ok := byID[source.StepID]
			if !ok {
				add("result_undeclared")
				continue
			}
			if !slices.Contains(step.DependsOn, source.StepID) {
				add("result_not_dependency")
			}
			if step.Role == "fuzzer" && producer.Role != "recon" || step.Role == "triage" && producer.Role != "fuzzer" {
				add("result_producer_role")
			}
		}
	}
	return len(plan.Steps), roles, issues
}

func autopilotLivePlanInputKinds(raw string) [][]string {
	out := [][]string{}
	var plan contract.Plan
	if len(raw) > 32<<10 || json.Unmarshal([]byte(raw), &plan) != nil || len(plan.Steps) > 32 {
		return out
	}
	for _, step := range plan.Steps {
		kinds := []string{}
		var input contract.PlanStepInput
		if json.Unmarshal(step.Input, &input) != nil || len(input.InputSources) > 64 {
			out = append(out, []string{"unknown"})
			continue
		}
		for _, source := range input.InputSources {
			kind := source.Kind
			if kind != "snapshot" && kind != "step_result" {
				kind = "unknown"
			}
			if !slices.Contains(kinds, kind) {
				kinds = append(kinds, kind)
			}
		}
		out = append(out, kinds)
	}
	return out
}

func TestAutopilotLivePlanGraphCategoriesNeverExposeValues(t *testing.T) {
	raw := `{"steps":[{"id":"PRIVATE_ID","role":"recon","objective":"PRIVATE_GOAL","input":{"input_sources":[{"kind":"snapshot","id":"PRIVATE_SNAPSHOT"}]},"depends_on":["PRIVATE_ID"]},{"id":"OTHER","role":"triage","input":{"input_sources":[{"kind":"step_result","step_id":"PRIVATE_ID"}]},"depends_on":[]}]}`
	n, roles, issues := autopilotLivePlanGraph(raw)
	if n != 2 || !slices.Equal(roles, []string{"recon", "triage"}) || !slices.Contains(issues, "dependency_cycle") || !slices.Contains(issues, "result_not_dependency") || !slices.Contains(issues, "result_producer_role") {
		t.Fatal("missing closed graph issue", n, roles, issues)
	}
	kinds := autopilotLivePlanInputKinds(raw)
	if len(kinds) != 2 || !slices.Equal(kinds[0], []string{"snapshot"}) || !slices.Equal(kinds[1], []string{"step_result"}) {
		t.Fatal("source kind diagnostic lost its closed relation", kinds)
	}
	out, _ := json.Marshal([]any{n, roles, issues, kinds})
	if strings.Contains(string(out), "PRIVATE") {
		t.Fatal("graph diagnostic leaked source values")
	}
	n, roles, issues = autopilotLivePlanGraph(`{"steps":[{"id":"r","role":"recon","input":{"input_sources":[]},"depends_on":[]},{"id":"f","role":"fuzzer","input":{"input_sources":[{"kind":"step_result","step_id":"r"}]},"depends_on":["r"]},{"id":"t","role":"triage","input":{"input_sources":[{"kind":"step_result","step_id":"f"}]},"depends_on":["f"]}]}`)
	if n != 3 || len(issues) != 0 || !slices.Equal(roles, []string{"recon", "fuzzer", "triage"}) {
		t.Fatal("valid relation graph was misclassified")
	}
}
