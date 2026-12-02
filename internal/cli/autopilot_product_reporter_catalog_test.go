package cli

import (
	"context"
	"encoding/json"
	"testing"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
	"github.com/google/uuid"
	spark "github.com/v0lka/sp4rk/llm"
)

func TestAutopilotProductReporterCatalogMatchesFixture(t *testing.T) {
	profiles, err := roles.LoadProfiles()
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.NewString()
	nativeInput := roles.Input{SchemaVersion: 1, TaskID: id, StepID: id, RoleID: "reporter", PlanVersion: 1, Objective: "Inspect the captured report source", ConstraintsRef: id, Input: roles.RoleInput{Sources: []roles.Source{{Kind: "snapshot", ID: id}}}}
	var finishSchema json.RawMessage
	caller := &autopilotProductStructuredFinishCaller{call: func(_ context.Context, request spark.ChatRequest) (*spark.ChatResponse, error) {
		for _, tool := range request.Tools {
			if tool.Name == "finish" {
				finishSchema = tool.InputSchema
			}
		}
		result := contract.RoleResult{SchemaVersion: 1, Outcome: "ready", Summary: "The fixture source was reviewed.", Data: json.RawMessage(`{"priority_finding_ids":[],"recommendations":[]}`), Limitations: []string{}, Questions: []string{}}
		return &spark.ChatResponse{Model: "reporter-catalog", StopReason: "tool_use", Message: spark.Message{Role: "assistant", ToolCalls: []spark.ToolCall{{ID: "native-finish", Name: "finish", Input: []byte(preparedProductJSON(t, result))}}}}, nil
	}}
	if _, err := roles.Run(context.Background(), roles.RunRequest{Profile: profiles["reporter"], Input: []byte(preparedProductJSON(t, nativeInput)), ModelIdentity: "openai/reporter-catalog", ContextTokens: 8192, OutputTokens: 1024, Caller: caller, Authorize: func(context.Context, string) error {
		t.Error("catalog fixture authorized a host effect")
		return nil
	}}); err != nil || len(finishSchema) == 0 {
		t.Fatal("native Reporter finish schema unavailable", err)
	}
	base := []string{"get_task_report_input", "get_step_result", "finish"}
	full := []string{"get_task_report_input", "get_step_result", "get_finding_detail", "get_finding_evidence", "finish"}
	for _, tc := range []struct {
		name   string
		decide func([]byte) (string, any, error)
		tools  []string
		wrong  []string
	}{
		{name: "empty_metadata", decide: autopilotProductMetadataDecision, tools: base, wrong: full},
		{name: "empty_http", decide: autopilotProductHTTPDecision, tools: base, wrong: full},
		{name: "empty_continuation", decide: (&autopilotProductContinuationModel{}).decide, tools: base, wrong: full},
		{name: "nonempty_finding", decide: autopilotProductFindingDecision, tools: full, wrong: base},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := roles.Input{SchemaVersion: 1, TaskID: uuid.NewString(), StepID: uuid.NewString(), RoleID: "reporter", PlanVersion: 1, Objective: "Report the captured source", ConstraintsRef: uuid.NewString(), Input: roles.RoleInput{Sources: []roles.Source{{Kind: "snapshot", ID: uuid.NewString()}}}}
			encoded, err := json.Marshal(input)
			if err != nil {
				t.Fatal(err)
			}
			request := func(names []string) []byte {
				t.Helper()
				catalog := []any{}
				for _, name := range names {
					function := map[string]any{"name": name}
					if name == "finish" {
						function["parameters"] = finishSchema
					}
					catalog = append(catalog, map[string]any{"function": function})
				}
				raw, err := json.Marshal(map[string]any{"tools": catalog, "messages": []any{map[string]string{"role": "user", "content": string(encoded)}}})
				if err != nil {
					t.Fatal(err)
				}
				return raw
			}
			tool, _, err := tc.decide(request(tc.tools))
			if err != nil || tool != "get_task_report_input" {
				t.Fatal("fixture rejected its expected native catalog", tool, err)
			}
			if _, _, err := tc.decide(request(tc.wrong)); err == nil {
				t.Fatal("fixture accepted the other manifest's native catalog")
			}
		})
	}
}
