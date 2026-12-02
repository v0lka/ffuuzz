package cli

import (
	"encoding/json"
	"testing"
)

func TestAutopilotProductMetadataPlanningJoinsCompactPageWithFreshBoundary(t *testing.T) {
	const taskID = "11111111-1111-4111-8111-111111111111"
	const policy = "22222222-2222-4222-8222-222222222222"
	const input = "33333333-3333-4333-8333-333333333333"
	const issued = "44444444-4444-5444-8444-444444444444"
	const foreign = "55555555-5555-5555-8555-555555555555"
	boundary := map[string]any{"phase": "planning", "state": "planning", "start_approved": false, "execution_allowed": false, "plan_version": 0, "constraints_ref": policy, "input_refs": []string{input}, "new_step_ids": []string{issued}}
	// The actual task page carries versioned observations, not authority. Even
	// injected copies of former authority fields must not replace the boundary.
	page := map[string]any{"task_id": taskID, "plan_version": 0, "steps": []any{}, "offset": 0, "limit": 8, "task_completed": false, "state": "running", "constraints_ref": foreign, "input_refs": []string{foreign}, "new_step_ids": []string{foreign}}
	messages := []autopilotProductModelMessage{
		{Role: "user", Content: preparedProductJSON(t, map[string]any{"phase": "planning", "start_approved": false, "execution_allowed": false, "constraints_ref": foreign, "input_refs": []string{foreign}, "new_step_ids": []string{foreign}})},
		preparedProductToolCall(t, "context", "get_task_context"),
		{Role: "tool", ToolCallID: "context", Content: preparedProductJSON(t, page)},
		{Role: "user", Content: preparedProductJSON(t, boundary)},
	}
	tool, args, err := autopilotProductMetadataDecision(preparedProductEnvelope(t, messages))
	var plan struct {
		Constraints string `json:"constraints_ref"`
		Steps       []struct {
			ID    string `json:"id"`
			Input struct {
				Sources []struct{ ID string } `json:"input_sources"`
			} `json:"input"`
		} `json:"steps"`
	}
	if err != nil || tool != "propose_plan" || json.Unmarshal([]byte(preparedProductJSON(t, args)), &plan) != nil || plan.Constraints != policy || len(plan.Steps) != 1 || plan.Steps[0].ID != issued || len(plan.Steps[0].Input.Sources) != 1 || plan.Steps[0].Input.Sources[0].ID != input {
		t.Fatal("compact observations did not retain current host-issued authority", tool, args, err)
	}
}

func TestAutopilotProductMetadataDoesNotRecoverAuthorityFromTaskPage(t *testing.T) {
	const taskID = "11111111-1111-4111-8111-111111111111"
	const policy = "22222222-2222-4222-8222-222222222222"
	const input = "33333333-3333-4333-8333-333333333333"
	const issued = "44444444-4444-5444-8444-444444444444"
	for _, fault := range []string{"constraints_ref", "input_refs", "new_step_ids", "state", "plan_version", "stale_page", "invalid_task_id"} {
		t.Run(fault, func(t *testing.T) {
			boundary := map[string]any{"phase": "planning", "state": "planning", "start_approved": false, "execution_allowed": false, "plan_version": 0, "constraints_ref": policy, "input_refs": []string{input}, "new_step_ids": []string{issued}}
			page := map[string]any{"task_id": taskID, "plan_version": 0, "state": "planning", "constraints_ref": policy, "input_refs": []string{input}, "new_step_ids": []string{issued}, "steps": []any{}}
			switch fault {
			case "stale_page":
				page["plan_version"] = 1
			case "invalid_task_id":
				page["task_id"] = "task-1"
			default:
				delete(boundary, fault)
			}
			messages := []autopilotProductModelMessage{
				preparedProductToolCall(t, "context", "get_task_context"),
				{Role: "tool", ToolCallID: "context", Content: preparedProductJSON(t, page)},
				{Role: "user", Content: preparedProductJSON(t, boundary)},
			}
			if tool, args, err := autopilotProductMetadataDecision(preparedProductEnvelope(t, messages)); err == nil || tool != "" || args != nil {
				t.Fatal("missing or stale boundary was replaced by tool observations", tool, args, err)
			}
		})
	}
}

func TestAutopilotProductMetadataRetainsPartialReporterOutcome(t *testing.T) {
	const reporter = "55555555-5555-4555-8555-555555555555"
	boundary := autopilotProductExecutionBoundary(2, reporter, "reporter")
	boundary["state"] = "running"
	page := map[string]any{"task_id": "11111111-1111-4111-8111-111111111111", "plan_version": 2, "steps": []any{map[string]any{"id": reporter, "role": "reporter", "status": "partial"}}}
	messages := []autopilotProductModelMessage{
		preparedProductToolCall(t, "context", "get_task_context"),
		{Role: "tool", ToolCallID: "context", Content: preparedProductJSON(t, page)},
		{Role: "user", Content: preparedProductJSON(t, boundary)},
	}
	tool, args, err := autopilotProductMetadataDecision(preparedProductEnvelope(t, messages))
	if err != nil || tool != "finish" || args == nil {
		t.Fatal("saved partial Reporter was rejected instead of retained", tool, args, err)
	}
	boundary["execution_context"].(map[string]any)["plan_step_count"] = 2
	messages[len(messages)-1].Content = preparedProductJSON(t, boundary)
	if tool, args, err := autopilotProductMetadataDecision(preparedProductEnvelope(t, messages)); err == nil || tool != "" || args != nil {
		t.Fatal("incomplete observed step page was treated as complete", tool, args, err)
	}
}
