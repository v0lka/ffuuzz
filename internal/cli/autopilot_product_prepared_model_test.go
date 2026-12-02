package cli

import (
	"encoding/json"
	"testing"
)

// These pure fixture tests make the product scenarios reject a regression back
// to an unnecessary model finish after a prepared pre-Start plan. Post-Start
// replans must still use the normal strict native finish protocol.
func TestAutopilotProductModelsRejectFinishCallAfterPreparedPlan(t *testing.T) {
	models := map[string]func([]byte) (string, any, error){
		"saved_metadata": autopilotProductMetadataDecision,
		"http_zero":      autopilotProductHTTPDecision,
		"finding":        autopilotProductFindingDecision,
	}
	for name, decide := range models {
		t.Run(name, func(t *testing.T) {
			const taskID = "11111111-1111-4111-8111-111111111111"
			const policyID = "22222222-2222-4222-8222-222222222222"
			const inputID = "33333333-3333-4333-8333-333333333333"
			issued := []string{"44444444-4444-5444-8444-444444444444", "55555555-5555-5555-8555-555555555555", "66666666-6666-5666-8666-666666666666"}
			context := map[string]any{"task_id": taskID, "goal": "Inspect selected fixture inputs", "state": "planning", "phase": "planning", "start_approved": false, "execution_allowed": false, "plan_version": 0, "constraints_ref": policyID, "input_refs": []string{inputID}, "steps": []any{}, "new_step_ids": issued}
			initial := autopilotProductModelMessage{Role: "user", Content: preparedProductJSON(t, context)}
			messages := []autopilotProductModelMessage{initial}
			tool, _, err := decide(preparedProductEnvelope(t, messages))
			if err != nil || tool != "get_task_context" {
				t.Fatal("scripted Planner did not first read current task facts", tool, err)
			}
			messages = append(messages,
				preparedProductToolCall(t, "context", "get_task_context"),
				autopilotProductModelMessage{Role: "tool", ToolCallID: "context", Content: preparedProductJSON(t, context)},
				initial,
			)
			tool, plan, err := decide(preparedProductEnvelope(t, messages))
			if err != nil || tool != "propose_plan" || plan == nil {
				t.Fatal("scripted Planner did not propose the explicit-input plan", tool, err)
			}
			var proposed struct {
				Steps []struct {
					ID string `json:"id"`
				} `json:"steps"`
			}
			if json.Unmarshal([]byte(preparedProductJSON(t, plan)), &proposed) != nil || len(proposed.Steps) == 0 || len(proposed.Steps) > len(issued) {
				t.Fatal("scripted Planner lost its finite issued step identities", plan)
			}
			for index, step := range proposed.Steps {
				if step.ID != issued[index] {
					t.Fatal("scripted Planner invented an ID instead of copying current host context", step.ID, issued[index])
				}
			}
			prepared := map[string]any{"plan_version": 1, "phase": "awaiting_user_start", "start_approved": false, "execution_allowed": false, "requires_user_start": true}
			messages = append(messages,
				preparedProductToolCall(t, "proposal", "propose_plan"),
				autopilotProductModelMessage{Role: "tool", ToolCallID: "proposal", Content: "<untrusted-content source=\"propose_plan\">\n" + preparedProductJSON(t, prepared) + "\n</untrusted-content>"},
				autopilotProductModelMessage{Role: "user", Content: preparedProductJSON(t, prepared)},
			)
			if tool, answer, err := decide(preparedProductEnvelope(t, messages)); err == nil || tool != "" || answer != nil {
				t.Fatal("product fixture accepted an extra model finish after PlanPrepared", tool, answer, err)
			}

			replanned := map[string]any{"plan_version": 2, "phase": "executing", "start_approved": true, "execution_allowed": true, "requires_user_start": false}
			postStart := []autopilotProductModelMessage{
				preparedProductToolCall(t, "replan", "propose_plan"),
				{Role: "tool", ToolCallID: "replan", Content: preparedProductJSON(t, replanned)},
				{Role: "user", Content: preparedProductJSON(t, replanned)},
			}
			tool, answer, err := decide(preparedProductEnvelope(t, postStart))
			if err != nil || tool != "finish" || answer == nil {
				t.Fatal("post-Start replan lost strict native finish", tool, answer, err)
			}
		})
	}
}

func TestAutopilotProductPlanFollowupRejectsMissingOrConflictingPhase(t *testing.T) {
	for _, text := range []string{
		`{}`,
		`{"requires_user_start":false}`,
		`{"phase":"executing","requires_user_start":false,"start_approved":false,"execution_allowed":true}`,
		`{"phase":"awaiting_user_start","requires_user_start":false,"start_approved":false,"execution_allowed":false}`,
		`{"phase":"executing","requires_user_start":true,"start_approved":true,"execution_allowed":true}`,
	} {
		if err := autopilotProductValidatePlanFollowup(json.RawMessage(text)); err == nil {
			t.Fatal("an invalid follow-up silently supplied model completion", text)
		}
	}
}

func preparedProductJSON(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func preparedProductToolCall(t *testing.T, id, name string) autopilotProductModelMessage {
	t.Helper()
	var message autopilotProductModelMessage
	if err := json.Unmarshal([]byte(preparedProductJSON(t, map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": id, "function": map[string]string{"name": name}}}})), &message); err != nil {
		t.Fatal(err)
	}
	return message
}

func preparedProductEnvelope(t *testing.T, messages []autopilotProductModelMessage) []byte {
	t.Helper()
	names, err := autopilotProductExpectedPlannerTools(messages)
	if err != nil {
		t.Fatal(err)
	}
	tools := []any{}
	for _, name := range append(names, "finish") {
		tools = append(tools, map[string]any{"type": "function", "function": map[string]string{"name": name}})
	}
	return []byte(preparedProductJSON(t, map[string]any{"messages": messages, "tools": tools}))
}
