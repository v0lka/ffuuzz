package cli

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
	"github.com/v0lka/sp4rk/agent"
	spark "github.com/v0lka/sp4rk/llm"
)

type autopilotProductStructuredFinishCaller struct {
	call func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error)
}

func (c *autopilotProductStructuredFinishCaller) Call(ctx context.Context, request spark.ChatRequest) (*spark.ChatResponse, error) {
	return c.call(ctx, request)
}

func (c *autopilotProductStructuredFinishCaller) WithStructuredFinish() agent.LLMCaller { return c }

func autopilotProductClosedFields(raw json.RawMessage, fields []string) bool {
	var schema struct {
		Type                 string                     `json:"type"`
		Properties           map[string]json.RawMessage `json:"properties"`
		Required             []string                   `json:"required"`
		AdditionalProperties *bool                      `json:"additionalProperties"`
	}
	if json.Unmarshal(raw, &schema) != nil || schema.Type != "object" || schema.AdditionalProperties == nil || *schema.AdditionalProperties || len(schema.Properties) != len(fields) || len(schema.Required) != len(fields) {
		return false
	}
	required := map[string]bool{}
	for _, field := range schema.Required {
		required[field] = true
	}
	for _, field := range fields {
		if schema.Properties[field] == nil || !required[field] {
			return false
		}
	}
	return true
}

// Product child replies use their actual complete result schema. Planner's
// independent finish.answer string is outside this child-only check.
func autopilotProductCheckChildFinish(raw []byte, role, responseTool string, response any) error {
	fields := map[string][]string{
		"recon":    {"operation_refs", "exchange_refs", "setup_dependencies", "coverage"},
		"fuzzer":   {"background_operation_refs", "campaign_refs", "run_refs", "statistics_refs", "finding_refs", "completion_condition", "pending_observation"},
		"triage":   {"finding_refs", "evidence_refs", "attempt_refs", "assessments"},
		"reporter": {"priority_finding_ids", "recommendations"},
	}[role]
	var request struct {
		Tools []struct {
			Function struct {
				Name       string          `json:"name"`
				Parameters json.RawMessage `json:"parameters"`
			} `json:"function"`
		} `json:"tools"`
	}
	if fields == nil || json.Unmarshal(raw, &request) != nil {
		return errors.New("invalid product child finish request")
	}
	var finish json.RawMessage
	for _, tool := range request.Tools {
		if tool.Function.Name == "finish" {
			if finish != nil {
				return errors.New("duplicate product child finish descriptor")
			}
			finish = tool.Function.Parameters
		}
	}
	var root struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if !autopilotProductClosedFields(finish, []string{"schema_version", "outcome", "summary", "data", "limitations", "questions"}) || json.Unmarshal(finish, &root) != nil || !autopilotProductClosedFields(root.Properties["data"], fields) {
		return errors.New("product child did not receive its complete structured finish schema")
	}
	schema, _, err := roles.CompileToolSchema(finish)
	if err != nil {
		return errors.New("product child finish schema is invalid")
	}
	if responseTool == "finish" {
		encoded, err := json.Marshal(response)
		if err != nil {
			return err
		}
		value, err := roles.ParseToolJSON(encoded)
		if err != nil || schema.Validate(value) != nil {
			return errors.New("product child reply does not match its actual structured finish schema")
		}
		if _, err := roles.ParseNativeResult(role, string(encoded)); err != nil {
			return errors.New("product child reply is not a complete typed role result")
		}
	}
	return nil
}

func TestAutopilotProductChildFinishIsTypedRoleResult(t *testing.T) {
	const id = "11111111-1111-4111-8111-111111111111"
	data := map[string]any{
		"recon":    roles.ReconData{OperationRefs: []string{}, ExchangeRefs: []string{}, SetupDependencies: []roles.SetupDependency{}, Coverage: roles.Coverage{UsableOperationRefs: []string{}, MissingInputs: []string{}}},
		"fuzzer":   roles.FuzzerData{OperationRefs: []string{id}, CampaignRefs: []string{id}, RunRefs: []string{id}, StatisticsRefs: []string{id}, FindingRefs: []string{}, CompletionCondition: "run_terminal"},
		"triage":   roles.TriageData{FindingRefs: []string{}, EvidenceRefs: []string{}, AttemptRefs: []string{}, Assessments: []roles.Assessment{}},
		"reporter": roles.ReporterData{PriorityFindingIDs: []string{}, Recommendations: []roles.Recommendation{}},
	}
	for role, payload := range data {
		t.Run(role, func(t *testing.T) {
			tool, arguments, err := autopilotProductRoleFinish("The selected fixture result is complete.", payload)
			result, typed := arguments.(contract.RoleResult)
			if role == "fuzzer" && typed {
				parsed, parseErr := roles.ParseNativeResult(role, preparedProductJSON(t, arguments))
				if parseErr != nil {
					t.Fatal(parseErr)
				}
				result = *parsed
			}
			if err != nil || tool != "finish" || !typed || roles.ValidateResult(role, &result) != nil {
				t.Fatal("child fixture did not return a genuine typed role result", role, tool, err)
			}
			var encoded map[string]json.RawMessage
			if json.Unmarshal([]byte(preparedProductJSON(t, arguments)), &encoded) != nil || len(encoded) != 6 || encoded["answer"] != nil || encoded["data"] == nil || len(encoded["data"]) == 0 || encoded["data"][0] != '{' {
				t.Fatal("child fixture used a Planner wrapper or escaped JSON string", encoded)
			}
			legacy := []byte(`{"tools":[{"function":{"name":"finish","parameters":{"type":"object","properties":{"answer":{"type":"string"}},"required":["answer"],"additionalProperties":false}}}]}`)
			if err := autopilotProductCheckChildFinish(legacy, role, "finish", arguments); err == nil {
				t.Fatal("legacy string schema masked the production structured contract")
			}
			profiles, err := roles.LoadProfiles()
			if err != nil {
				t.Fatal(err)
			}
			calls := 0
			caller := &autopilotProductStructuredFinishCaller{call: func(_ context.Context, request spark.ChatRequest) (*spark.ChatResponse, error) {
				calls++
				tools := []any{}
				for _, tool := range request.Tools {
					tools = append(tools, map[string]any{"type": "function", "function": map[string]any{"name": tool.Name, "parameters": tool.InputSchema}})
				}
				wire, err := json.Marshal(map[string]any{"tools": tools})
				if err != nil {
					return nil, err
				}
				if err := autopilotProductCheckChildFinish(wire, role, "finish", arguments); err != nil {
					return nil, err
				}
				input, err := json.Marshal(arguments)
				if err != nil {
					return nil, err
				}
				if err := autopilotProductCheckChildFinish(wire, role, "finish", map[string]string{"answer": string(input)}); err == nil {
					return nil, errors.New("actual structured role schema accepted an escaped string wrapper")
				}
				return &spark.ChatResponse{Model: "product-finish-fixture", StopReason: "tool_use", Message: spark.Message{Role: "assistant", ToolCalls: []spark.ToolCall{{ID: "native-product-finish", Name: "finish", Input: input}}}}, nil
			}}
			input, _ := json.Marshal(roles.Input{SchemaVersion: 1, TaskID: id, StepID: id, PlanVersion: 1, RoleID: role, Objective: "Inspect selected fixture data", ConstraintsRef: id, Input: roles.RoleInput{Sources: []roles.Source{{Kind: "snapshot", ID: id}}}})
			actual, err := roles.Run(context.Background(), roles.RunRequest{Profile: profiles[role], Caller: caller, ModelIdentity: "openai/product-finish-fixture", ContextTokens: 8192, OutputTokens: 1024, Input: input, Authorize: func(context.Context, string) error {
				t.Error("a finish-only fixture authorized a host effect")
				return nil
			}})
			if err != nil || actual == nil || actual.Outcome != "ready" || calls != 1 {
				t.Fatal("typed fixture reply did not pass the actual native structured finish boundary", actual, err, calls)
			}
		})
	}
}
