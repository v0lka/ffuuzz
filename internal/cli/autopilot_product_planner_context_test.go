package cli

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"ffuuzz/internal/autopilot/contract"
	"github.com/google/uuid"
)

type autopilotProductTaskPage struct {
	TaskID      string                    `json:"task_id"`
	PlanVersion *int64                    `json:"plan_version"`
	Steps       *[]contract.AutopilotStep `json:"steps"`
}

func TestAutopilotProductControllersShareCurrentBoundary(t *testing.T) {
	const taskID = "11111111-1111-4111-8111-111111111111"
	const policy = "22222222-2222-4222-8222-222222222222"
	const input = "33333333-3333-4333-8333-333333333333"
	const foreign = "55555555-5555-5555-8555-555555555555"
	issued := []string{"44444444-4444-5444-8444-444444444444", "66666666-6666-5666-8666-666666666666", "77777777-7777-5777-8777-777777777777"}
	for name, decide := range map[string]func(map[string]json.RawMessage, string) (string, any, error){"metadata": autopilotProductPlannerDecision, "http": autopilotProductHTTPPlanner} {
		t.Run(name, func(t *testing.T) {
			for _, fault := range []string{"none", "constraints_ref", "input_refs", "new_step_ids", "state", "plan_version", "stale_page"} {
				t.Run(fault, func(t *testing.T) {
					boundary := map[string]any{"phase": "planning", "state": "planning", "start_approved": false, "execution_allowed": false, "plan_version": 0, "constraints_ref": policy, "input_refs": []string{input}, "new_step_ids": issued}
					page := map[string]any{"task_id": taskID, "plan_version": 0, "steps": []any{}, "state": "planning", "constraints_ref": foreign, "input_refs": []string{foreign}, "new_step_ids": []string{foreign}}
					if fault == "stale_page" {
						page["plan_version"] = 1
					} else if fault != "none" {
						delete(boundary, fault)
					}
					observations := map[string]json.RawMessage{"get_task_context": json.RawMessage(preparedProductJSON(t, page)), autopilotProductPlannerBoundaryKey: json.RawMessage(preparedProductJSON(t, boundary))}
					tool, args, err := decide(observations, "get_task_context")
					if fault != "none" {
						if err == nil || tool != "" || args != nil {
							t.Fatal("stale or missing host authority was accepted", tool, args, err)
						}
						return
					}
					raw := preparedProductJSON(t, args)
					if err != nil || tool != "propose_plan" || strings.Contains(raw, foreign) || !strings.Contains(raw, issued[0]) || !strings.Contains(raw, input) || !strings.Contains(raw, policy) {
						t.Fatal("controller did not use current host-issued plan authority", tool, args, err)
					}
				})
			}
		})
	}
}

type autopilotProductPlannerBoundary struct {
	State          contract.State `json:"state"`
	PlanVersion    *int64         `json:"plan_version"`
	ConstraintsRef string         `json:"constraints_ref"`
	InputRefs      []string       `json:"input_refs"`
	Execution      *struct {
		PlanStepCount *int `json:"plan_step_count"`
	} `json:"execution_context"`
}

// Both product controllers read observations from the compact page and authority
// only from the latest host boundary. A stale page cannot revive an old approval.
func autopilotProductPlannerContext(observations map[string]json.RawMessage) (autopilotProductTaskPage, autopilotProductPlannerBoundary, autopilotProductPlannerPhase, error) {
	var task autopilotProductTaskPage
	var current autopilotProductPlannerBoundary
	var phase autopilotProductPlannerPhase
	if json.Unmarshal(observations["get_task_context"], &task) != nil || task.PlanVersion == nil || task.Steps == nil {
		return task, current, phase, errors.New("Planner did not receive task context")
	}
	taskID, taskIDErr := uuid.Parse(task.TaskID)
	boundary := observations[autopilotProductPlannerBoundaryKey]
	phase, err := autopilotProductReadPlannerPhase([]autopilotProductModelMessage{{Role: "user", Content: string(boundary)}})
	if taskIDErr != nil || taskID.String() != task.TaskID || err != nil || json.Unmarshal(boundary, &current) != nil || current.PlanVersion == nil || *current.PlanVersion != *task.PlanVersion {
		return task, current, phase, errors.New("Planner task page does not match the current host boundary")
	}
	if *task.PlanVersion == 0 {
		constraints, constraintsErr := uuid.Parse(current.ConstraintsRef)
		if current.State != contract.Planning || phase.Phase != "planning" || phase.StartApproved || len(current.InputRefs) != 1 || constraintsErr != nil || constraints.String() != current.ConstraintsRef {
			return task, current, phase, errors.New("configured input is missing")
		}
		input, inputErr := uuid.Parse(current.InputRefs[0])
		if inputErr != nil || input.String() != current.InputRefs[0] {
			return task, current, phase, errors.New("configured input identity is invalid")
		}
	}
	return task, current, phase, nil
}
