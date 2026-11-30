package llm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/config"
	"ffuuzz/internal/model"
	"github.com/v0lka/sp4rk/agent"
	spark "github.com/v0lka/sp4rk/llm"
	"github.com/v0lka/sp4rk/memory"
	"github.com/v0lka/sp4rk/tools"
)

func agentFixture(t *testing.T, handler http.HandlerFunc, options AgentOptions) *AgentCaller {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	if options.ContextTokens == 0 {
		options.ContextTokens = 8192
	}
	caller, err := NewAgentCaller(config.LLMConfig{Enabled: true, Model: "fixture-local", APIKey: "fixture-key", BaseURL: server.URL + "/v1", MaxTokens: 256, Timeout: time.Second}, options)
	if err != nil {
		t.Fatal(err)
	}
	return caller
}

func agentRequest() spark.ChatRequest {
	finish := agent.NewFinishTool()
	return spark.ChatRequest{Messages: []spark.Message{{Role: "user", Content: "Inspect selected inputs"}}, Tools: []spark.ToolDefinition{
		{Name: "inspect_inputs", Description: "Read selected inputs", InputSchema: json.RawMessage(`{"type":"object","properties":{"selection":{"type":"object","properties":{"limit":{"type":"integer","minimum":1,"maximum":5}},"required":["limit"]}},"required":["selection"]}`)},
		{Name: finish.Name(), Description: finish.Description(), InputSchema: finish.InputSchema()},
	}, MaxTokens: 128, CallPurpose: spark.CallPurposeExecutor}
}

func agentEnvelope(name, arguments string) map[string]any {
	return map[string]any{"choices": []any{map[string]any{"finish_reason": "tool_calls", "message": map[string]any{"role": "assistant", "content": "", "tool_calls": []any{map[string]any{"id": "call-1", "type": "function", "function": map[string]any{"name": name, "arguments": arguments}}}}}}, "usage": map[string]any{"prompt_tokens": 35, "completion_tokens": 12}}
}

func writeAgentEnvelope(t *testing.T, w http.ResponseWriter, envelope any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(envelope); err != nil {
		t.Error(err)
	}
}

type agentReadTool struct{ calls atomic.Int32 }

func (t *agentReadTool) Name() string        { return "inspect_inputs" }
func (t *agentReadTool) Description() string { return "Read selected inputs" }
func (t *agentReadTool) InputSchema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"selection":{"type":"object","properties":{"limit":{"type":"integer","minimum":1,"maximum":5}},"required":["limit"]}},"required":["selection"]}`)
}
func (t *agentReadTool) DefaultPolicy() tools.ToolPolicy { return tools.PolicyAlwaysAllow }
func (t *agentReadTool) IsUntrusted() bool               { return false }
func (t *agentReadTool) Execute(context.Context, json.RawMessage) (tools.ToolResult, error) {
	t.calls.Add(1)
	return tools.ToolResult{Content: "selected inputs ready"}, nil
}

func TestAgentNativeExecutorToolThenFinish(t *testing.T) {
	var calls atomic.Int32
	var observations []AgentCallUsage
	caller := agentFixture(t, func(w http.ResponseWriter, r *http.Request) {
		var request map[string]any
		if json.NewDecoder(r.Body).Decode(&request) != nil {
			t.Error("bad request")
		}
		if r.URL.Path != "/v1/chat/completions" || request["model"] != "fixture-local" || request["stream"] != false || request["parallel_tool_calls"] != false || request["tool_choice"] != "required" || request["max_completion_tokens"] != nil || request["response_format"] != nil {
			t.Error("agent wire policy lost")
		}
		if calls.Add(1) == 1 {
			envelope := agentEnvelope("inspect_inputs", `{"selection":{"limit":2}}`)
			message := envelope["choices"].([]any)[0].(map[string]any)["message"].(map[string]any)
			message["reasoning_content"] = "PRIVATE_REASONING"
			writeAgentEnvelope(t, w, envelope)
		} else {
			messages := request["messages"].([]any)
			found := false
			for _, raw := range messages {
				if message, ok := raw.(map[string]any); ok && message["role"] == "tool" && message["content"] == "selected inputs ready" && message["tool_call_id"] == "call-1" {
					found = true
				}
			}
			if !found {
				t.Error("native tool result was not round-tripped")
			}
			writeAgentEnvelope(t, w, agentEnvelope("finish", `{"answer":"{\"outcome\":\"ready\"}"}`))
		}
	}, AgentOptions{RequireExplicitFinish: true, UsageObserver: func(usage AgentCallUsage) { observations = append(observations, usage) }})
	registry := tools.NewToolRegistry()
	read := &agentReadTool{}
	registry.Register(read)
	executor := agent.NewExecutor(caller, registry, 4)
	executor.SetLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))
	window := memory.NewContextWindow(memory.ContextWindowConfig{SystemPrompt: "Read inputs and finish", ModelMeta: spark.ModelMetadata{ContextWindow: 8192, OutputLimit: 128}, Tracker: spark.NewContextTokenTracker(spark.NewSimpleTokenCounter())})
	window.SetTask("Read selected inputs")
	result, err := executor.Run(context.Background(), registry.List(), window)
	if err != nil || result == nil || !result.Finished || result.Output != `{"outcome":"ready"}` || read.calls.Load() != 1 || calls.Load() != 2 {
		t.Fatalf("native SDK flow failed: result=%+v err=%v calls=%d", result, err, calls.Load())
	}
	for _, step := range result.Steps {
		if step.ReasoningContent != "" || len(step.ReasoningItems) != 0 || strings.Contains(step.Thought, "PRIVATE_REASONING") {
			t.Fatal("reasoning reached SDK history")
		}
	}
	if len(observations) != 2 || observations[0].Estimated || !observations[0].Attempted || observations[0].Failed || observations[0].InputTokens != 35 {
		t.Fatal("native call usage lost", observations)
	}
}

func TestAgentRejectsUnsafeEnvelopeBeforeToolExecution(t *testing.T) {
	for _, mode := range []string{"unknown", "multiple", "refusal", "legacy", "duplicate", "nested_duplicate", "unknown_field", "nested_unknown", "range", "type", "not_object", "trailing", "truncated", "mismatched_stop", "empty_id", "finish_extra", "finish_empty", "exponent", "negative_exponent", "content_limit", "arguments_limit", "multiple_choices", "negative_usage", "huge_usage", "usage_string", "provider_error"} {
		t.Run(mode, func(t *testing.T) {
			var usage AgentCallUsage
			caller := agentFixture(t, func(w http.ResponseWriter, _ *http.Request) {
				envelope := agentEnvelope("inspect_inputs", `{"selection":{"limit":2}}`)
				choices := envelope["choices"].([]any)
				choice := choices[0].(map[string]any)
				message := choice["message"].(map[string]any)
				calls := message["tool_calls"].([]any)
				call := calls[0].(map[string]any)
				function := call["function"].(map[string]any)
				switch mode {
				case "unknown":
					function["name"] = "shell_exec"
				case "multiple":
					message["tool_calls"] = append(calls, calls[0])
				case "refusal":
					message["refusal"] = "PRIVATE_REFUSAL"
				case "legacy":
					message["function_call"] = map[string]any{"name": "PRIVATE_TOOL"}
				case "duplicate":
					function["arguments"] = `{"selection":{"limit":2},"selection":{"limit":3}}`
				case "nested_duplicate":
					function["arguments"] = `{"selection":{"limit":2,"limit":3}}`
				case "unknown_field":
					function["arguments"] = `{"selection":{"limit":2},"target":"PRIVATE_TARGET"}`
				case "nested_unknown":
					function["arguments"] = `{"selection":{"limit":2,"target":"PRIVATE_TARGET"}}`
				case "range":
					function["arguments"] = `{"selection":{"limit":99}}`
				case "type":
					function["arguments"] = `{"selection":{"limit":"2"}}`
				case "not_object":
					function["arguments"] = `[]`
				case "trailing":
					function["arguments"] = `{"selection":{"limit":2}} {}`
				case "truncated":
					choice["finish_reason"] = "length"
				case "mismatched_stop":
					choice["finish_reason"] = "stop"
				case "empty_id":
					call["id"] = ""
				case "finish_extra":
					function["name"], function["arguments"] = "finish", `{"answer":"ok","extra":true}`
				case "finish_empty":
					function["name"], function["arguments"] = "finish", `{"answer":" "}`
				case "exponent":
					function["arguments"] = `{"selection":{"limit":1e999999999}}`
				case "negative_exponent":
					function["arguments"] = `{"selection":{"limit":1e-999999999}}`
				case "content_limit":
					message["content"] = strings.Repeat("x", maxAgentTextBytes+1)
				case "arguments_limit":
					function["arguments"] = strings.Repeat("x", maxAgentTextBytes+1)
				case "multiple_choices":
					envelope["choices"] = append(choices, choices[0])
				case "negative_usage":
					envelope["usage"] = map[string]any{"prompt_tokens": -1, "completion_tokens": 2}
				case "huge_usage":
					envelope["usage"] = map[string]any{"prompt_tokens": 1_000_000_001, "completion_tokens": 2}
				case "usage_string":
					envelope["usage"] = "PRIVATE_USAGE"
				case "provider_error":
					envelope["error"] = map[string]any{"message": "PRIVATE_ERROR"}
				}
				writeAgentEnvelope(t, w, envelope)
			}, AgentOptions{RequireExplicitFinish: true, UsageObserver: func(value AgentCallUsage) { usage = value }})
			registry := tools.NewToolRegistry()
			read := &agentReadTool{}
			registry.Register(read)
			executor := agent.NewExecutor(caller, registry, 2)
			executor.SetLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))
			window := memory.NewContextWindow(memory.ContextWindowConfig{ModelMeta: spark.ModelMetadata{ContextWindow: 8192, OutputLimit: 128}})
			window.SetTask("Read selected inputs")
			result, err := executor.Run(context.Background(), registry.List(), window)
			if err == nil || read.calls.Load() != 0 || result != nil && result.Finished || strings.Contains(err.Error(), "PRIVATE_") {
				t.Fatalf("unsafe response reached executor: result=%+v err=%v toolcalls=%d", result, err, read.calls.Load())
			}
			if !usage.Failed || !usage.Attempted {
				t.Fatal("failed attempt accounting lost", usage)
			}
		})
	}
}

func TestAgentTextCompletionPolicyAndUsage(t *testing.T) {
	for _, tc := range []struct {
		name         string
		strict       bool
		purpose      spark.CallPurpose
		missingUsage bool
		wantErr      bool
	}{
		{"planner", false, spark.CallPurposeExecutor, false, false},
		{"child", true, spark.CallPurposeExecutor, false, true},
		{"child_default", true, spark.CallPurposeDefault, false, true},
		{"routing", true, spark.CallPurposeRouting, false, false},
		{"compaction", true, spark.CallPurposeCompaction, false, false},
		{"summarization", true, spark.CallPurposeSummarization, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			observations := []AgentCallUsage{}
			caller := agentFixture(t, func(w http.ResponseWriter, r *http.Request) {
				var wire map[string]any
				if json.NewDecoder(r.Body).Decode(&wire) != nil {
					t.Error("invalid agent wire request")
				}
				choice, present := wire["tool_choice"]
				if tc.wantErr && choice != "required" || !tc.wantErr && present {
					t.Error("native tool requirement did not follow this call's completion policy")
				}
				envelope := map[string]any{"choices": []any{map[string]any{"finish_reason": "stop", "message": map[string]any{"role": "assistant", "content": "Question?  \n", "reasoning_content": "PRIVATE_REASONING"}}}}
				if !tc.missingUsage {
					envelope["usage"] = map[string]int{"prompt_tokens": 0, "completion_tokens": 0}
				}
				writeAgentEnvelope(t, w, envelope)
			}, AgentOptions{RequireExplicitFinish: tc.strict, UsageObserver: func(value AgentCallUsage) { observations = append(observations, value) }})
			request := agentRequest()
			request.CallPurpose = tc.purpose
			response, err := caller.Call(context.Background(), request)
			if (err != nil) != tc.wantErr {
				t.Fatalf("completion policy: %v", err)
			}
			if err == nil && (response.Message.Content != "Question?  \n" || response.Message.ReasoningContent != "" || response.Reasoning != "") {
				t.Fatal("original text/reasoning boundary lost")
			}
			if len(observations) != 1 || !observations[0].Attempted || observations[0].Failed != tc.wantErr || observations[0].Estimated != tc.missingUsage {
				t.Fatal("usage provenance lost", observations)
			}
			if tc.missingUsage && (observations[0].InputTokens <= 0 || observations[0].OutputTokens != 128) {
				t.Fatal("missing usage not conservatively reserved")
			}
		})
	}
}

func TestAgentPreflightBoundsAndNumericSchemas(t *testing.T) {
	for _, mode := range []string{"model", "protocol", "multimodal", "messages", "context", "duplicate_tools", "bad_schema", "remote_ref", "local_ref", "schema_number", "missing_finish", "tool_count", "schema_depth", "argument_depth"} {
		t.Run(mode, func(t *testing.T) {
			var calls atomic.Int32
			observations := []AgentCallUsage{}
			caller := agentFixture(t, func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				writeAgentEnvelope(t, w, agentEnvelope("finish", `{"answer":"ok"}`))
			}, AgentOptions{RequireExplicitFinish: true, UsageObserver: func(value AgentCallUsage) { observations = append(observations, value) }})
			request := agentRequest()
			switch mode {
			case "model":
				request.Model = "other"
			case "protocol":
				request.Protocol = spark.ProtocolResponses
			case "multimodal":
				request.Messages[0].ContentBlocks = []spark.ContentBlock{{Type: "image", ImageB64: "AA==", MediaType: "image/png"}}
			case "messages":
				request.Messages[0].Content = strings.Repeat("x", maxPromptBytes+1)
			case "context":
				request.Messages[0].Content = strings.Repeat("x", 40_000)
			case "duplicate_tools":
				request.Tools = append(request.Tools, request.Tools[0])
			case "bad_schema":
				request.Tools[0].InputSchema = json.RawMessage(`{"type":"object","type":"object"}`)
			case "remote_ref":
				request.Tools[0].InputSchema = json.RawMessage(`{"type":"object","properties":{"x":{"$ref":"https://PRIVATE_SCHEMA.invalid/x"}}}`)
			case "local_ref":
				request.Tools[0].InputSchema = json.RawMessage(`{"type":"object","properties":{"x":{"$ref":"#"}}}`)
			case "schema_number":
				request.Tools[0].InputSchema = json.RawMessage(`{"type":"object","properties":{"x":{"type":"number","minimum":1e999999999}}}`)
			case "missing_finish":
				request.Tools = request.Tools[:1]
			case "tool_count":
				for range maxAgentTools {
					request.Tools = append(request.Tools, request.Tools[0])
				}
			case "schema_depth":
				request.Tools[0].InputSchema = json.RawMessage(`{"type":"object","properties":{"x":{"enum":[` + strings.Repeat("[", 20) + `1` + strings.Repeat("]", 20) + `]}}}`)
			case "argument_depth":
				request.Messages = append(request.Messages, spark.Message{Role: "assistant", ToolCalls: []spark.ToolCall{{ID: "a", Name: "inspect_inputs", Input: json.RawMessage(`{"x":` + strings.Repeat("[", 20) + `1` + strings.Repeat("]", 20) + `}`)}}})
			}
			if response, err := caller.Call(context.Background(), request); err == nil || response != nil || strings.Contains(err.Error(), "PRIVATE_") {
				t.Fatal("unsafe request admitted", err)
			}
			if calls.Load() != 0 || len(observations) != 1 || observations[0].Attempted || !observations[0].Failed || observations[0].InputTokens != 0 || observations[0].OutputTokens != 0 {
				t.Fatal("preflight spent inference", calls.Load(), observations)
			}
		})
	}
}

func TestAgentSingleAttemptSafeFailures(t *testing.T) {
	for _, tc := range []struct {
		status int
		code   string
	}{{401, "LLM_AUTH_FAILED"}, {404, "LLM_MODEL_UNAVAILABLE"}, {429, "LLM_RATE_LIMITED"}, {503, "LLM_UNAVAILABLE"}, {400, "LLM_REQUEST_FAILED"}, {0, "LLM_REQUEST_FAILED"}} {
		t.Run(tc.code+http.StatusText(tc.status), func(t *testing.T) {
			var calls atomic.Int32
			var usage AgentCallUsage
			caller := agentFixture(t, func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				if tc.status == 0 {
					connection, _, err := w.(http.Hijacker).Hijack()
					if err != nil {
						t.Error(err)
						return
					}
					_ = connection.Close()
					return
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte("PRIVATE_PROVIDER_BODY"))
			}, AgentOptions{UsageObserver: func(value AgentCallUsage) { usage = value }})
			_, err := caller.Call(context.Background(), agentRequest())
			var failure *model.LLMError
			if !errors.As(err, &failure) || failure.Code != tc.code || strings.Contains(err.Error(), "PRIVATE_") || calls.Load() != 1 {
				t.Fatal("failure category or single attempt lost", err, calls.Load())
			}
			if !usage.Attempted || !usage.Failed || !usage.Estimated || usage.OutputTokens != 128 {
				t.Fatal("unknown failure usage refunded", usage)
			}
		})
	}
}

func TestAgentCancellationAndConcurrentIsolation(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "PRIVATE_HOSTED_KEY")
	t.Setenv("OPENAI_ORG_ID", "PRIVATE_HOSTED_ORG")
	t.Setenv("OPENAI_PROJECT_ID", "PRIVATE_HOSTED_PROJECT")
	var calls atomic.Int32
	var observerCalls atomic.Int32
	caller := agentFixture(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "Bearer fixture-key" || r.Header.Get("OpenAI-Organization") != "" || r.Header.Get("OpenAI-Project") != "" {
			t.Error("hosted environment leaked")
		}
		writeAgentEnvelope(t, w, agentEnvelope("finish", `{"answer":"ok"}`))
	}, AgentOptions{RequireExplicitFinish: true, UsageObserver: func(AgentCallUsage) { observerCalls.Add(1) }})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := caller.Call(ctx, agentRequest()); !errors.Is(err, context.Canceled) {
		t.Fatal("cancellation identity lost", err)
	}
	var group sync.WaitGroup
	for range 12 {
		group.Go(func() {
			response, err := caller.Call(context.Background(), agentRequest())
			if err != nil || response == nil || len(response.Message.ToolCalls) != 1 || response.Message.ToolCalls[0].Name != "finish" {
				t.Error("parallel call state mixed", err)
			}
		})
	}
	group.Wait()
	if calls.Load() != 12 || observerCalls.Load() != 13 {
		t.Fatal("observer or cancellation dispatch lost", calls.Load(), observerCalls.Load())
	}
}

func TestAgentConstructorRequiresExplicitContext(t *testing.T) {
	if caller, err := NewAgentCaller(config.LLMConfig{}, AgentOptions{}); caller != nil || !errors.Is(err, ErrBackendUnavailable) {
		t.Fatal("disabled agent backend admitted", err)
	}
	for _, limit := range []int{0, -1, 256, 2_000_001} {
		if caller, err := NewAgentCaller(config.LLMConfig{Enabled: true, Model: "fixture", MaxTokens: 256}, AgentOptions{ContextTokens: limit}); caller != nil || err == nil {
			t.Fatal("invalid context admitted", limit)
		}
	}
}
