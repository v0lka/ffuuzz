package cli

import (
	"encoding/json"
	"testing"

	"ffuuzz/internal/autopilot/policy"
	"github.com/google/uuid"
)

func TestEveryProductPlannerControllerTracksReportingFinishPostcondition(t *testing.T) {
	controllers := map[string]func([]byte) (string, any, error){"metadata": autopilotProductMetadataDecision, "http": autopilotProductHTTPDecision, "finding": autopilotProductFindingDecision}
	for name, decide := range controllers {
		t.Run(name, func(t *testing.T) {
			for _, settled := range []bool{false, true} {
				t.Run(map[bool]string{false: "pending", true: "settled"}[settled], func(t *testing.T) {
					step := uuid.NewString()
					boundary := autopilotProductExecutionBoundary(2, step, "reporter")
					boundary["state"], boundary["reporting_step_id"], boundary["reporting_finish_allowed"] = "running", step, settled
					status, want := "pending", "delegate_role"
					if settled {
						status, want = "completed", "finish"
					}
					page := map[string]any{"task_id": uuid.NewString(), "plan_version": 2, "steps": []any{map[string]any{"id": step, "role": "reporter", "status": status}}}
					messages := []autopilotProductModelMessage{preparedProductToolCall(t, "context", "get_task_context"), {Role: "tool", ToolCallID: "context", Content: preparedProductJSON(t, page)}, {Role: "user", Content: preparedProductJSON(t, boundary)}}
					envelope := func(finish bool) []byte {
						tools := []map[string]any{}
						for _, tool := range policy.ToolNames("planner") {
							if tool != "propose_plan" && tool != "inspect_inputs" && (!finish || tool != "delegate_role") {
								tools = append(tools, map[string]any{"function": map[string]string{"name": tool}})
							}
						}
						if finish {
							tools = append(tools, map[string]any{"function": map[string]string{"name": "finish"}})
						}
						raw, err := json.Marshal(map[string]any{"messages": messages, "tools": tools})
						if err != nil {
							t.Fatal(err)
						}
						return raw
					}
					tool, _, err := decide(envelope(settled))
					if err != nil || tool != want {
						t.Fatal("controller did not follow actual reporting phase", tool, err)
					}
					if _, _, err := decide(envelope(!settled)); err == nil {
						t.Fatal("controller accepted a stale finish catalogue")
					}
					if settled {
						var stale map[string]any
						if err := json.Unmarshal(envelope(true), &stale); err != nil {
							t.Fatal(err)
						}
						stale["tools"] = append(stale["tools"].([]any), map[string]any{"function": map[string]string{"name": "delegate_role"}})
						raw, err := json.Marshal(stale)
						if err != nil {
							t.Fatal(err)
						}
						if _, _, err := decide(raw); err == nil {
							t.Fatal("settled reporting catalogue retained delegation authority")
						}
					}
				})
			}
		})
	}
}
