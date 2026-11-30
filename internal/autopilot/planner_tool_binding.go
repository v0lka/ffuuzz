package autopilot

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"

	"ffuuzz/internal/autopilot/contract"
	"github.com/v0lka/sp4rk/tools"
)

// Tool descriptors and their compiled admission schemas live for one native
// interaction. Bind only references that remain stable across ordinary replans;
// a trusted selection/approval change requires a fresh interaction.
type plannerToolBinding struct {
	inputRefs      []string
	constraintsRef string
	started        bool
	stepIDs        []string
	planningMode   contract.PlanningMode
	newStepIDs     []string
	stepRoles      map[string]string
}

func bindPlannerTools(view *contract.View) plannerToolBinding {
	task := view.Document.Task
	ref := task.ConstraintsRef
	started := !task.StartedAt.IsZero()
	if started {
		ref = task.ApprovedConstraintsRef
	}
	identities := bindPlannerSteps(view)
	roles := make(map[string]string, len(view.Document.Steps))
	for id, step := range view.Document.Steps {
		roles[id] = step.Role
	}
	return plannerToolBinding{inputRefs: slices.Clone(task.InputRefs), constraintsRef: ref, started: started, stepIDs: identities.IDs, planningMode: task.PlanningMode, newStepIDs: identities.NewIDs, stepRoles: roles}
}

func (b plannerToolBinding) matches(view *contract.View) bool {
	current := bindPlannerTools(view)
	if b.started != current.started || b.constraintsRef != current.constraintsRef || b.planningMode != current.planningMode || !slices.Equal(b.inputRefs, current.inputRefs) {
		return false
	}
	// Own replans consume identities from the fixed advertised set. A trusted
	// external plan introducing another identity needs a fresh interaction.
	for id, step := range view.Document.Steps {
		if !slices.Contains(b.stepIDs, id) {
			return false
		}
		if b.planningMode == "" {
			continue
		}
		if original, exists := b.stepRoles[id]; exists {
			if original != step.Role {
				return false
			}
		} else if !b.planningMode.AllowsNewRole(step.Role) {
			return false
		}
	}
	return true
}

func plannerBoundIDSchema(refs []string) string {
	raw, _ := json.Marshal(refs)
	return strings.TrimSuffix(plannerCanonicalIDSchema, "}") + `,"enum":` + string(raw) + `}`
}

// Harmony renders enum values as a TypeScript union at every occurrence. An
// equivalent finite pattern keeps creation admission exact while presenting
// string instead of repeating the issued UUID union in every role branch.
func plannerIssuedIDSchema(refs []string) string {
	var schema map[string]any
	if json.Unmarshal([]byte(plannerCanonicalIDSchema), &schema) != nil {
		return ""
	}
	escaped := make([]string, 0, len(refs))
	for _, ref := range refs {
		if validID(ref) {
			escaped = append(escaped, regexp.QuoteMeta(ref))
		}
	}
	schema["pattern"] = "^(?:" + strings.Join(escaped, "|") + ")$"
	// Keep exact enum equality even in regex engines whose $ anchor may match
	// immediately before a final newline. Canonical UUIDs are 36 ASCII bytes.
	schema["minLength"], schema["maxLength"] = 36, 36
	raw, _ := json.Marshal(schema)
	return string(raw)
}

func plannerBoundPlanSchema(inputRefs []string, constraintsRef string) string {
	return plannerBindPlanReferences(plannerPlanSchema, inputRefs, constraintsRef)
}

func plannerBindPlanReferences(schema string, inputRefs []string, constraintsRef string) string {
	// Reporter consumes a separate host-prepared report snapshot, which is not
	// a selected input. Only the ordinary multi-source branches are narrowed.
	items := plannerResultSourceSchema
	if len(inputRefs) > 0 {
		snapshot := strings.Replace(plannerSnapshotSourceSchema, plannerCanonicalIDSchema, plannerBoundIDSchema(inputRefs), 1)
		items = `{"oneOf":[` + snapshot + `,` + plannerResultSourceSchema + `]}`
	}
	sources := `{"type":"array","minItems":1,"maxItems":64,"uniqueItems":true,"items":` + items + `}`
	schema = strings.ReplaceAll(schema, plannerSourcesSchema, sources)
	reconSources := strings.TrimSuffix(sources, "}") + `,"contains":` + plannerSnapshotSourceSchema + `}`
	schema = strings.ReplaceAll(schema, plannerReconSourcesSchema, reconSources)
	return strings.Replace(schema, `"constraints_ref":`+plannerCanonicalIDSchema, `"constraints_ref":`+plannerBoundIDSchema([]string{constraintsRef}), 1)
}

func (b plannerToolBinding) planSchema() string {
	if b.planningMode == "" {
		schema := plannerBoundPlanSchema(b.inputRefs, b.constraintsRef)
		// No report-source capability is supplied to ordinary planning. Retain
		// accepted Reporter identities, but let Workspace prepare new reporting.
		reportIDs := []string{}
		for id, role := range b.stepRoles {
			if role == "reporter" {
				reportIDs = append(reportIDs, id)
			}
		}
		slices.Sort(reportIDs)
		if len(reportIDs) == 0 {
			schema = strings.Replace(schema, ","+plannerReporterStepSchema, "", 1)
		} else {
			reporter := strings.Replace(plannerReporterStepSchema, plannerStepIDField, `"id":`+plannerIssuedIDSchema(reportIDs)+`,"objective":`, 1)
			schema = strings.Replace(schema, plannerReporterStepSchema, reporter, 1)
		}
		return strings.ReplaceAll(schema, plannerStepIDField, `"id":`+plannerIssuedIDSchema(b.stepIDs)+`,"objective":`)
	}
	// Each role keeps a complete native branch. Existing identities retain their
	// role; unused identities are advertised only for roles this task may add.
	branches := []string{}
	for _, role := range []struct{ name, schema string }{{"recon", plannerReconStepSchema}, {"fuzzer", plannerFuzzerStepSchema}, {"triage", plannerTriageStepSchema}, {"reporter", plannerReporterStepSchema}} {
		ids := []string{}
		for id, existingRole := range b.stepRoles {
			if existingRole == role.name {
				ids = append(ids, id)
			}
		}
		slices.Sort(ids)
		if b.planningMode.AllowsNewRole(role.name) {
			ids = append(ids, b.newStepIDs...)
		}
		if len(ids) > 0 {
			branches = append(branches, strings.Replace(role.schema, plannerStepIDField, `"id":`+plannerIssuedIDSchema(ids)+`,"objective":`, 1))
		}
	}
	all := strings.Join([]string{plannerReconStepSchema, plannerFuzzerStepSchema, plannerTriageStepSchema, plannerReporterStepSchema}, ",")
	schema := strings.Replace(plannerPlanSchema, all, strings.Join(branches, ","), 1)
	return plannerBindPlanReferences(schema, b.inputRefs, b.constraintsRef)
}

type plannerBoundTool struct {
	tools.Tool
	schema      json.RawMessage
	description string
}

func (t plannerBoundTool) InputSchema() json.RawMessage { return t.schema }
func (t plannerBoundTool) Group() tools.ToolGroup       { return tools.ToolGroupOf(t.Tool) }
func (t plannerBoundTool) Description() string {
	if t.description != "" {
		return t.description
	}
	return t.Tool.Description()
}

func (b plannerToolBinding) tools(catalog []tools.Tool) []tools.Tool {
	selected := make([]tools.Tool, 0, len(catalog))
	for _, tool := range catalog {
		schema := string(tool.InputSchema())
		switch tool.Name() {
		case "inspect_inputs":
			if len(b.inputRefs) == 0 {
				continue
			}
			schema = strings.Replace(schema, `"snapshot_id":`+plannerCanonicalIDSchema, `"snapshot_id":`+plannerBoundIDSchema(b.inputRefs), 1)
		case "propose_plan":
			if b.constraintsRef == "" || len(b.stepIDs) == 0 {
				continue
			}
			schema = b.planSchema()
			// Cross-references remain canonical IDs. Plan admission requires
			// every dependency to be declared in this plan and every result
			// source to be both declared and a dependency; pool membership
			// alone would not establish either property.
		default:
			selected = append(selected, tool)
			continue
		}
		selected = append(selected, plannerBoundTool{Tool: tool, schema: json.RawMessage(schema)})
	}
	return selected
}
