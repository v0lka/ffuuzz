package autopilot

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"ffuuzz/internal/autopilot/contract"
	"github.com/google/uuid"
)

func TestPlannerTaskContextRetainsVersionedPagesWithoutDuplicateAuthority(t *testing.T) {
	view := executionContextView(12)
	task := &view.Document.Task
	task.Goal = "Preserve the exact goal: \"saved metadata\""
	task.GoalVersion = 3
	task.ConstraintsRef, task.ApprovedConstraintsRef = uuid.NewString(), uuid.NewString()
	task.InputRefs = []string{uuid.NewString()}
	task.Usage.ModelCalls = 7
	view.Document.Plans[0].Steps[8].Objective = strings.Repeat("x", 513)
	raw, err := plannerTaskContext(view, 8, 8)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(raw), &fields) != nil {
		t.Fatal("invalid page JSON")
	}
	keys := make([]string, 0, len(fields))
	for key := range fields {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	if !slices.Equal(keys, []string{"limit", "offset", "plan_version", "steps", "task_completed", "task_id", "usage"}) || strings.Contains(raw, "PRIVATE_EXECUTION") {
		t.Fatal("step page repeated authority or exposed private input", keys)
	}
	var page struct {
		TaskID      string         `json:"task_id"`
		PlanVersion int64          `json:"plan_version"`
		Usage       contract.Usage `json:"usage"`
		Offset      int            `json:"offset"`
		Limit       int            `json:"limit"`
		Steps       []struct {
			ID, Role, Objective, Status string
			Required                    bool
			DependsOn                   []string `json:"depends_on"`
		} `json:"steps"`
	}
	if json.Unmarshal([]byte(raw), &page) != nil || page.TaskID != task.ID || page.PlanVersion != task.PlanVersion || page.Usage != task.Usage || page.Offset != 8 || page.Limit != 8 || len(page.Steps) != 4 {
		t.Fatal("compact page lost observed version, usage or pagination")
	}
	for i, step := range page.Steps {
		planned := view.Document.Plans[0].Steps[i+8]
		objective := planned.Objective
		if len(objective) > 512 {
			objective = "Objective retained in the accepted plan"
		}
		if step.ID != planned.ID || step.Role != planned.Role || step.Objective != objective || step.Status != view.Document.Steps[planned.ID].Status || step.Required != planned.Required || !reflect.DeepEqual(step.DependsOn, planned.DependsOn) {
			t.Fatal("compact page changed saved step order or presentation")
		}
	}
	initial, err := plannerInitialContext(view)
	var goal struct{ Goal string }
	if err != nil || json.Unmarshal([]byte(initial), &goal) != nil || goal.Goal != task.Goal {
		t.Fatal("initial context lost the exact goal")
	}
	guidance := []contract.Message{{ID: uuid.NewString(), Kind: "user", Text: "Retain this exact guidance"}}
	boundary, err := plannerBoundaryContext(view, task.GoalVersion, task.PlanVersion, guidance)
	var fresh struct {
		plannerPhaseProjection
		InputRefs []string                 `json:"input_refs"`
		Policy    string                   `json:"approved_constraints_ref"`
		Limits    contract.Limits          `json:"limits"`
		Execution *plannerExecutionContext `json:"execution_context"`
		NewIDs    []string                 `json:"new_step_ids"`
		Messages  []contract.Message       `json:"user_messages"`
	}
	if err != nil || json.Unmarshal([]byte(boundary), &fresh) != nil || !fresh.ExecutionAllowed || !slices.Equal(fresh.InputRefs, task.InputRefs) || fresh.Policy != task.ApprovedConstraintsRef || fresh.Limits != task.Limits || fresh.Execution == nil || fresh.Execution.CandidateCount != 12 || !slices.Equal(fresh.NewIDs, bindPlannerSteps(view).NewIDs) || !reflect.DeepEqual(fresh.Messages, guidance) {
		t.Fatal("fresh boundary lost authority, candidate identities or exact user guidance")
	}
}
