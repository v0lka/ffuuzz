package cli

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/google/uuid"
)

func TestAutopilotProductReportingCatalogFollowsOnlyLatestPurpose(t *testing.T) {
	const ordinary = `{"phase":"executing","start_approved":true,"execution_allowed":true}`
	reporting := `{"phase":"executing","start_approved":true,"execution_allowed":true,"reporting_step_id":"` + uuid.NewString() + `"}`
	for _, test := range []struct {
		name     string
		contents []string
		report   bool
	}{
		{"ordinary", []string{ordinary}, false},
		{"reporting", []string{ordinary, reporting}, true},
		{"fresh_ordinary", []string{reporting, ordinary}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			messages := []autopilotProductModelMessage{}
			for _, content := range test.contents {
				messages = append(messages, autopilotProductModelMessage{Role: "user", Content: content})
			}
			names, err := autopilotProductExpectedPlannerTools(messages)
			if err != nil || slices.Contains(names, "propose_plan") == test.report || !slices.Contains(names, "delegate_role") || !slices.Contains(names, "ask_user") {
				t.Fatal("reporting capabilities did not follow the latest host purpose", names, err)
			}
			check := func(toolNames []string) error {
				tools := []map[string]any{}
				for _, name := range toolNames {
					tools = append(tools, map[string]any{"function": map[string]string{"name": name}})
				}
				raw, _ := json.Marshal(map[string]any{"messages": messages, "tools": tools})
				_, err := autopilotProductCheckPlannerRequest(raw)
				return err
			}
			if err := check(append(slices.Clone(names), "finish")); err != nil {
				t.Fatal("exact native purpose catalog rejected", err)
			}
			if test.report && check(append(slices.Clone(names), "finish", "propose_plan")) == nil {
				t.Fatal("reporting request advertised a forbidden plan write")
			}
		})
	}
	for _, content := range []string{
		`{"phase":"planning","start_approved":false,"execution_allowed":false,"reporting_step_id":"` + uuid.NewString() + `"}`,
		`{"phase":"executing","start_approved":true,"execution_allowed":true,"reporting_step_id":null}`,
		`{"phase":"executing","start_approved":true,"execution_allowed":true,"reporting_step_id":"not-a-uuid"}`,
	} {
		if _, err := autopilotProductExpectedPlannerTools([]autopilotProductModelMessage{{Role: "user", Content: content}}); err == nil {
			t.Fatal("invalid reporting purpose was accepted")
		}
	}
}
