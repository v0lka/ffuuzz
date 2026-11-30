package cli

import (
	"encoding/json"
	"reflect"
	"testing"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
)

func TestAutopilotBrowserCanaryUsesActualStructuredRoleFinish(t *testing.T) {
	const payload = `<img src=x onerror="window.autopilotModelExecuted=true"> saved metadata only`
	name, arguments, err := autopilotProductRoleFinish("Original safe summary", roles.ReporterData{PriorityFindingIDs: []string{}, Recommendations: []roles.Recommendation{}})
	if err != nil || name != "finish" {
		t.Fatal("invalid real product fixture", err)
	}
	before := arguments.(contract.RoleResult)
	result, err := autopilotBrowserRoleSummary(arguments, payload)
	if err != nil || result.Summary != payload || before.Summary != "Original safe summary" ||
		!reflect.DeepEqual(result.Data, before.Data) || !reflect.DeepEqual(result.Limitations, before.Limitations) || !reflect.DeepEqual(result.Questions, before.Questions) || result.Outcome != before.Outcome {
		t.Fatal("browser canary was lost or changed role facts", err)
	}
	encoded, err := json.Marshal(result)
	var shape map[string]json.RawMessage
	if err != nil || json.Unmarshal(encoded, &shape) != nil || len(shape) != 6 || shape["answer"] != nil {
		t.Fatal("browser canary restored an obsolete answer wrapper", err)
	}
	parsed, err := roles.ParseResult("reporter", string(encoded))
	if err != nil || parsed.Summary != payload {
		t.Fatal("the XSS payload never reaches an admitted structured role result", err)
	}
	if _, err := autopilotBrowserRoleSummary(map[string]string{"answer": string(encoded)}, payload); err == nil {
		t.Fatal("an obsolete wrapper silently bypassed canary injection")
	}
}
