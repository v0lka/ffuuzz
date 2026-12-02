package roles

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"ffuuzz/internal/autopilot/contract"
	"github.com/google/uuid"
	"github.com/v0lka/sp4rk/agent"
	spark "github.com/v0lka/sp4rk/llm"
	"github.com/v0lka/sp4rk/tools"
)

type structuredFinishFactory struct {
	runnerCallerFunc
	clone  agent.LLMCaller
	clones int
}

func (f *structuredFinishFactory) WithStructuredFinish() agent.LLMCaller {
	f.clones++
	return f.clone
}

func TestStructuredFinishNativeReadThenFinishForFourRoles(t *testing.T) {
	for role, toolName := range map[string]string{"recon": "inspect_inputs", "fuzzer": "get_mutation_catalog", "triage": "list_findings", "reporter": "get_task_report_input"} {
		t.Run(role, func(t *testing.T) {
			req, answer := runnerFixture(t, role)
			req.ContextTokens = 8192
			calls, reads, authorizations := 0, 0, 0
			req.Tools = []tools.Tool{runnerReadTool(toolName, func(context.Context, json.RawMessage) (tools.ToolResult, error) {
				reads++
				return tools.ToolResult{Content: `{"observed":"immutable scoped metadata"}`}, nil
			})}
			req.Authorize = func(context.Context, string) error { authorizations++; return nil }
			factory := &structuredFinishFactory{runnerCallerFunc: func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
				t.Error("original nonstructured caller was invoked instead of its immutable clone")
				return nil, contract.ErrInvalid
			}}
			factory.clone = runnerCallerFunc(func(_ context.Context, request spark.ChatRequest) (*spark.ChatResponse, error) {
				calls++
				for _, definition := range request.Tools {
					if definition.Name != "finish" {
						continue
					}
					var shape struct {
						Properties map[string]json.RawMessage `json:"properties"`
					}
					if json.Unmarshal(definition.InputSchema, &shape) != nil || len(shape.Properties) != 6 || shape.Properties["answer"] != nil || shape.Properties["data"] == nil {
						return nil, errors.New("native SDK did not advertise the complete role-result shape")
					}
				}
				if strings.Contains(request.Messages[0].Content, "The required `data` shape") || strings.Contains(request.Messages[0].Content, "If it exposes") || strings.Contains(request.Messages[0].Content, "```json") || !strings.Contains(request.Messages[0].Content, "do not print a tool call") {
					return nil, errors.New("structured system prompt retained duplicate schema or conflicting string-wire instructions")
				}
				if role == "recon" {
					cost := spark.NewSimpleTokenCounter().CountMessages(request.Messages) + spark.EstimateToolDefinitions(request.Tools) + request.MaxTokens
					if cost > req.ContextTokens*9/10 || request.MaxTokens != 2048 {
						return nil, errors.New("real structured descriptors exceeded the unchanged 8k/2048 allowance")
					}
				}
				if role == "reporter" {
					for _, policy := range []string{"completion of the assigned report", "a running state does not require waiting", "A complete, exact snapshot with zero findings", "Use partial when a concrete missing, unread or omitted source", "the host decides task completion"} {
						if !strings.Contains(request.Messages[0].Content, policy) {
							return nil, errors.New("native Reporter system prompt lost reporting readiness policy")
						}
					}
				}
				if calls == 1 {
					return runnerResponse(toolName, []byte(`{"page":0}`)), nil
				}
				wire := answer
				if role == "fuzzer" {
					wire = strings.Replace(wire, `"operation_refs"`, `"background_operation_refs"`, 1)
				}
				return runnerResponse("finish", []byte(wire)), nil
			})
			req.Caller = factory
			result, err := Run(context.Background(), req)
			if err != nil || result == nil || result.Outcome != "ready" || calls != 2 || reads != 1 || authorizations != 1 || factory.clones != 1 {
				t.Fatal("genuine native structured finish lost role execution/trajectory validation", result, err, calls, reads, authorizations, factory.clones)
			}
		})
	}
}

func TestReporterStructuredFinishPreservesDeclaredOutcome(t *testing.T) {
	for _, tc := range []struct {
		name, outcome, source  string
		limitations, questions []string
	}{
		{
			name: "ready_running_complete_zero_findings", outcome: "ready",
			source:      `{"summary":{"state":"running","manifest_complete":true,"counts_exact":true,"unique_findings":0,"gap_count":0,"gaps":[],"run_count":0,"step_count":0},"findings":[],"step_refs":[],"more":false}`,
			limitations: []string{"No active HTTP checks were requested."}, questions: []string{},
		},
		{
			name: "partial_saved_input_unavailable", outcome: "partial",
			source:      `{"summary":{"state":"running","manifest_complete":false,"counts_exact":false,"unique_findings":0,"gap_count":1,"gaps":["input_unavailable"],"run_count":0,"step_count":0},"findings":[],"step_refs":[],"more":false}`,
			limitations: []string{"A required saved input could not be read."}, questions: []string{},
		},
		{
			name: "needs_input_missing_requirement", outcome: "needs_input",
			source:      `{"summary":{"state":"running","manifest_complete":false,"counts_exact":false,"unique_findings":0,"gap_count":1,"gaps":["input_unavailable"],"run_count":0,"step_count":0},"findings":[],"step_refs":[],"more":false}`,
			limitations: []string{}, questions: []string{"Which required saved recording should be selected?"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, _ := runnerFixture(t, "reporter")
			req.ContextTokens = 8192
			declared := contract.RoleResult{SchemaVersion: 1, Outcome: tc.outcome, Summary: "The saved source was reviewed within the Reporter scope.", Data: encodeContract(t, ReporterData{PriorityFindingIDs: []string{}, Recommendations: []Recommendation{}}), Limitations: tc.limitations, Questions: tc.questions}
			answer := encodeContract(t, declared)
			finish := runnerResponse("finish", answer)
			calls, reads, authorizations := 0, 0, 0
			req.Tools = []tools.Tool{runnerReadTool("get_task_report_input", func(context.Context, json.RawMessage) (tools.ToolResult, error) {
				reads++
				return tools.ToolResult{Content: tc.source}, nil
			})}
			req.Authorize = func(_ context.Context, name string) error {
				if name != "get_task_report_input" {
					t.Error("authorized a tool outside the Reporter fixture")
				}
				authorizations++
				return nil
			}
			factory := &structuredFinishFactory{runnerCallerFunc: func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
				t.Error("native structured capability was bypassed")
				return nil, contract.ErrInvalid
			}}
			factory.clone = runnerCallerFunc(func(_ context.Context, request spark.ChatRequest) (*spark.ChatResponse, error) {
				calls++
				if calls == 1 {
					return runnerResponse("get_task_report_input", []byte(`{"page":0}`)), nil
				}
				last := request.Messages[len(request.Messages)-1]
				if last.Role != "tool" || !strings.Contains(last.Content, "<untrusted-content") || !strings.Contains(last.Content, tc.source) {
					return nil, errors.New("Reporter did not receive the unchanged bounded source through its native read")
				}
				return finish, nil
			})
			req.Caller = factory
			result, err := Run(context.Background(), req)
			if err != nil || result == nil || calls != 2 || reads != 1 || authorizations != 1 || factory.clones != 1 {
				t.Fatal("Reporter native read/finish flow failed", result, err, calls, reads, authorizations, factory.clones)
			}
			if !bytes.Equal(encodeContract(t, result), answer) || !bytes.Equal(finish.Message.ToolCalls[0].Input, answer) {
				t.Fatal("Reporter outcome, public result, or caller-owned native arguments were changed")
			}
		})
	}
}

func TestStructuredFinishProjectionPreservesActualCallIDAndExactJSON(t *testing.T) {
	req, answer := runnerFixture(t, "recon")
	registry, descriptors, err := prepareRunnerTools(req, true)
	if err != nil {
		t.Fatal(err)
	}
	var pretty bytes.Buffer
	if json.Indent(&pretty, []byte(answer), "", "  ") != nil {
		t.Fatal("invalid fixture")
	}
	raw := append([]byte(" \n"), pretty.Bytes()...)
	original := runnerResponse("finish", raw)
	original.Message.ToolCalls[0].ID = "actual-native-finish-id"
	original.Reasoning = "PRIVATE_REASONING_CANARY"
	caller := &runnerCaller{caller: runnerCallerFunc(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) { return original, nil }), tools: registry.entries, outputTokens: 2048, modelIdentity: "openai/fixture-model", maxCalls: 1, roleID: "recon", structured: true}
	definitions := make([]spark.ToolDefinition, len(descriptors))
	for i, descriptor := range descriptors {
		definitions[i] = spark.ToolDefinition{Name: descriptor.Name, Description: descriptor.Description, InputSchema: descriptor.InputSchema}
	}
	projected, err := caller.Call(context.Background(), spark.ChatRequest{MaxTokens: 2048, Tools: definitions})
	if err != nil || projected == nil {
		t.Fatal("valid genuine finish did not project into native SDK form", err)
	}
	call := projected.Message.ToolCalls[0]
	got, err := runnerFinish(call.Input)
	if err != nil || call.Name != "finish" || call.ID != original.Message.ToolCalls[0].ID || got != string(raw) || caller.finishID != call.ID || !bytes.Equal(caller.finishInput, call.Input) || caller.finishAnswer != string(raw) || projected.Reasoning != "" || !bytes.Equal(original.Message.ToolCalls[0].Input, raw) {
		t.Fatal("projection fabricated identity, normalized original JSON or changed caller-owned bytes", err)
	}
}

func TestStructuredFinishRejectsInvalidObjectsAndNeverSalvagesText(t *testing.T) {
	for _, kind := range []string{"missing_field", "null_array", "extra_field", "wrong_role_data", "duplicate_ref", "duplicate_key", "partial_without_limitation", "needs_input_without_question", "legacy_answer", "plain_json_text", "printed_tool_call", "multiple_calls"} {
		t.Run(kind, func(t *testing.T) {
			req, answer := runnerFixture(t, "recon")
			var fields map[string]any
			_ = json.Unmarshal([]byte(answer), &fields)
			switch kind {
			case "missing_field":
				delete(fields, "questions")
			case "null_array":
				fields["limitations"] = nil
			case "extra_field":
				fields["approval"] = true
			case "wrong_role_data":
				fields["data"] = contractData("reporter")
			case "duplicate_ref":
				fields["data"].(map[string]any)["operation_refs"] = []string{contractID, contractID}
			case "partial_without_limitation":
				fields["outcome"] = "partial"
			case "needs_input_without_question":
				fields["outcome"] = "needs_input"
			}
			raw := encodeContract(t, fields)
			if kind == "duplicate_key" {
				raw = bytes.Replace(raw, []byte(`"schema_version":1`), []byte(`"schema_version":1,"schema_version":1`), 1)
			}
			response := runnerResponse("finish", raw)
			switch kind {
			case "legacy_answer":
				response = runnerFinishResponse(t, answer)
			case "plain_json_text", "printed_tool_call":
				response.StopReason, response.Message.ToolCalls, response.Message.Content = "stop", nil, string(raw)
				if kind == "printed_tool_call" {
					response.Message.Content = `functions.finish(` + string(raw) + `)`
				}
			case "multiple_calls":
				response.Message.ToolCalls = append(response.Message.ToolCalls, response.Message.ToolCalls[0])
			}
			calls := 0
			req.Caller = &structuredFinishFactory{clone: runnerCallerFunc(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) { calls++; return response, nil })}
			result, err := Run(context.Background(), req)
			if result != nil || !errors.Is(err, contract.ErrInvalid) || calls != 1 {
				t.Fatal("invalid object or printed text became a native completion", result, err, calls)
			}
		})
	}
}

func TestStructuredFinishKeepsBothOriginalAndEncodedWrapperByteCaps(t *testing.T) {
	req, _ := runnerFixture(t, "recon")
	result := contractResult(t, "recon")
	result.Outcome, result.Limitations = "partial", []string{}
	for range 15 {
		result.Limitations = append(result.Limitations, strings.Repeat("L", 2048))
	}
	base := encodeContract(t, result)
	remaining := (32 << 10) - 40 - len(base) - 3
	if remaining < 1 || remaining > 2048 {
		t.Fatal("invalid near-limit fixture", remaining)
	}
	result.Limitations = append(result.Limitations, strings.Repeat("L", remaining))
	raw := encodeContract(t, result)
	wrapped := encodeContract(t, map[string]string{"answer": string(raw)})
	if len(raw) > 32<<10 || len(wrapped) <= 32<<10 || ValidateResult("recon", &result) != nil {
		t.Fatal("fixture did not isolate serialized SDK wrapper expansion")
	}
	calls := 0
	req.Caller = &structuredFinishFactory{clone: runnerCallerFunc(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
		calls++
		return runnerResponse("finish", raw), nil
	})}
	validated, err := Run(context.Background(), req)
	if validated != nil || !errors.Is(err, contract.ErrLimit) || calls != 1 {
		t.Fatal("bridge increased its existing encoded argument cap", validated, err, calls)
	}
	raw = append(raw, bytes.Repeat([]byte(" "), 128)...)
	validated, err = Run(context.Background(), req)
	if validated != nil || !errors.Is(err, contract.ErrInvalid) || calls != 2 {
		t.Fatal("structured source arguments exceeded the unchanged raw byte cap", validated, err, calls)
	}
}

func TestStructuredRoleSchemasPreserveStrictEnvelopeAndReferenceBounds(t *testing.T) {
	for _, role := range []string{"recon", "fuzzer", "triage", "reporter"} {
		t.Run(role, func(t *testing.T) {
			rawSchema, err := fullSchemaFor(role)
			if err != nil {
				t.Fatal(err)
			}
			schema, _, err := runnerSchema(rawSchema)
			if err != nil {
				t.Fatal(err)
			}
			result := contractResult(t, role)
			var value map[string]any
			_ = json.Unmarshal(encodeContract(t, result), &value)
			if schema.Validate(value) != nil {
				t.Fatal("complete role result did not pass its advertised schema")
			}
			refField := map[string]string{"recon": "operation_refs", "fuzzer": "operation_refs", "triage": "finding_refs", "reporter": "priority_finding_ids"}[role]
			refs := []string{contractID}
			for len(refs) < 65 {
				refs = append(refs, uuid.NewString())
			}
			for _, size := range []int{64, 65} {
				value["data"].(map[string]any)[refField] = refs[:size]
				wire := encodeContract(t, value)
				parsed, parseErr := runnerJSON(wire)
				_, hostErr := ParseResult(role, string(wire))
				if parseErr != nil || (schema.Validate(parsed) == nil) != (size == 64) || (hostErr == nil) != (size == 64) {
					t.Fatal("structured schema drifted from the existing bounded reference contract", size, hostErr)
				}
			}
			value["data"].(map[string]any)[refField] = []string{contractID, contractID}
			parsed, err := runnerJSON(encodeContract(t, value))
			if err != nil || schema.Validate(parsed) == nil {
				t.Fatal("structured schema admitted duplicate references")
			}
		})
	}
}

func TestStructuredProfileRetainsTrailingAndFutureSemanticPolicy(t *testing.T) {
	profiles, err := LoadProfiles()
	if err != nil {
		t.Fatal(err)
	}
	for role, profile := range profiles {
		const rule = "FUTURE_SEMANTIC_POLICY_MUST_REMAIN"
		body := structuredProfileBody(profile.Body + "\n\n" + rule)
		if !strings.Contains(body, rule) || !strings.Contains(body, "UTF-8 bytes") && !strings.Contains(body, "4096 bytes") || strings.Contains(body, "```json") || strings.Contains(body, "If it exposes") {
			t.Fatal("structured prompt removed byte/policy bounds or kept redundant schema instructions", role)
		}
	}
}

type structuredMetadataCaller struct {
	runnerCallerFunc
	identity string
	limit    int
}

func (c structuredMetadataCaller) ModelIdentity() string { return c.identity }
func (c structuredMetadataCaller) ContextLimit() int     { return c.limit }

type structuredMetadataFactory struct {
	structuredMetadataCaller
	clone agent.LLMCaller
}

func (f structuredMetadataFactory) WithStructuredFinish() agent.LLMCaller { return f.clone }

func TestStructuredFinishFactoryCannotChangeKnownModelOrContext(t *testing.T) {
	for _, kind := range []string{"nil", "different_model", "different_context", "missing_metadata"} {
		t.Run(kind, func(t *testing.T) {
			req, answer := runnerFixture(t, "recon")
			calls := 0
			call := runnerCallerFunc(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
				calls++
				return runnerResponse("finish", []byte(answer)), nil
			})
			original := structuredMetadataCaller{runnerCallerFunc: call, identity: req.ModelIdentity, limit: req.ContextTokens}
			clone := original
			var returned agent.LLMCaller = clone
			switch kind {
			case "nil":
				returned = nil
			case "different_model":
				clone.identity = "openai/another-model"
				returned = clone
			case "different_context":
				clone.limit = req.ContextTokens / 2
				returned = clone
			case "missing_metadata":
				returned = call
			}
			req.Caller = structuredMetadataFactory{structuredMetadataCaller: original, clone: returned}
			result, err := Run(context.Background(), req)
			if result != nil || !errors.Is(err, contract.ErrInvalid) || calls != 0 {
				t.Fatal("structured capability changed or discarded trusted caller metadata", kind, result, err, calls)
			}
		})
	}
}
