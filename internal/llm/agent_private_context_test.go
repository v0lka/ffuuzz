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
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/config"
	"github.com/v0lka/sp4rk/agent"
	spark "github.com/v0lka/sp4rk/llm"
	"github.com/v0lka/sp4rk/memory"
	"github.com/v0lka/sp4rk/tools"
)

const privateContextCanary = "SYNTHETIC_PRIVATE_CONTEXT_"

func privateContextRequest() spark.ChatRequest {
	request := agentRequest()
	request.Messages = append([]spark.Message{{Role: "system", Content: "Inspect immutable inputs using native tools."}}, request.Messages...)
	return request
}

func privateContextEnvelope(id, name, arguments string, fields map[string]any) map[string]any {
	envelope := agentEnvelope(name, arguments)
	message := envelope["choices"].([]any)[0].(map[string]any)["message"].(map[string]any)
	message["tool_calls"].([]any)[0].(map[string]any)["id"] = id
	for key, value := range fields {
		message[key] = value
	}
	return envelope
}

func privateContextContinuation(request spark.ChatRequest, response *spark.ChatResponse, result string) spark.ChatRequest {
	request.Messages = append(append([]spark.Message(nil), request.Messages...), response.Message,
		spark.Message{Role: "tool", ToolCallID: response.Message.ToolCalls[0].ID, Content: result})
	return request
}

func privateContextWire(t *testing.T, r *http.Request) map[string]map[string]string {
	t.Helper()
	var body struct {
		Messages []struct {
			Role             string `json:"role"`
			Reasoning        string `json:"reasoning"`
			ReasoningContent string `json:"reasoning_content"`
			ToolCalls        []struct {
				ID string `json:"id"`
			} `json:"tool_calls"`
		} `json:"messages"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		t.Error("cannot decode native HTTP request", err)
		return nil
	}
	found := make(map[string]map[string]string)
	for _, message := range body.Messages {
		if message.Reasoning == "" && message.ReasoningContent == "" {
			continue
		}
		if message.Role != "assistant" || len(message.ToolCalls) != 1 {
			t.Error("private context was attached outside a native assistant call")
			continue
		}
		fields := make(map[string]string)
		if message.Reasoning != "" {
			fields["reasoning"] = message.Reasoning
		}
		if message.ReasoningContent != "" {
			fields["reasoning_content"] = message.ReasoningContent
		}
		found[message.ToolCalls[0].ID] = fields
	}
	return found
}

func privateContextPublic(t *testing.T, response *spark.ChatResponse) {
	t.Helper()
	if response == nil {
		t.Fatal("missing normalized native response")
	}
	raw, err := json.Marshal(response)
	if err != nil || strings.Contains(string(raw), privateContextCanary) || response.Reasoning != "" || response.Message.ReasoningContent != "" || len(response.Message.ReasoningItems) != 0 {
		t.Fatal("private context escaped the HTTP transport")
	}
}

func TestAgentPrivateContextNativeRoundTripAndPublicTrajectory(t *testing.T) {
	const first = privateContextCanary + "FIRST"
	const second = privateContextCanary + "SECOND"
	var calls atomic.Int32
	caller := agentFixture(t, func(w http.ResponseWriter, r *http.Request) {
		found := privateContextWire(t, r)
		switch calls.Add(1) {
		case 1:
			if len(found) != 0 {
				t.Error("initial inference contained private context")
			}
			writeAgentEnvelope(t, w, privateContextEnvelope("private-read-1", "inspect_inputs", `{ "selection" : { "limit" : 2 } }`, map[string]any{"reasoning": first, "reasoning_content": "", "content": "inspection acknowledgment  \n"}))
		case 2:
			if len(found) != 1 || found["private-read-1"]["reasoning"] != first || len(found["private-read-1"]) != 1 {
				t.Error("first genuine native analysis did not round-trip in its original provider field")
			}
			writeAgentEnvelope(t, w, privateContextEnvelope("private-read-2", "inspect_inputs", `{"selection":{"limit":3}}`, map[string]any{"reasoning_content": second}))
		case 3:
			if len(found) != 2 || found["private-read-1"]["reasoning"] != first || found["private-read-2"]["reasoning_content"] != second {
				t.Error("private context was lost before the native finish")
			}
			writeAgentEnvelope(t, w, privateContextEnvelope("private-finish", "finish", `{"answer":"inspection complete"}`, nil))
		default:
			t.Error("native completion repeated inference")
		}
	}, AgentOptions{RequireExplicitFinish: true})
	registry := tools.NewToolRegistry()
	read := &agentReadTool{}
	registry.Register(read)
	executor := agent.NewExecutor(caller, registry, 4)
	executor.SetLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))
	window := memory.NewContextWindow(memory.ContextWindowConfig{
		SystemPrompt: "Inspect selected inputs and finish natively",
		ModelMeta:    spark.ModelMetadata{ContextWindow: 8192, OutputLimit: 128},
		Tracker:      spark.NewContextTokenTracker(spark.NewSimpleTokenCounter()),
	})
	window.SetTask("Read selected saved inputs")
	result, err := executor.Run(context.Background(), registry.List(), window)
	if err != nil || result == nil || !result.Finished || result.Output != "inspection complete" || calls.Load() != 3 || read.calls.Load() != 2 {
		t.Fatal("private native round-trip failed", err, calls.Load(), read.calls.Load())
	}
	raw, err := json.Marshal(result)
	if err != nil || strings.Contains(string(raw), privateContextCanary) {
		t.Fatal("private context reached the native result or trajectory")
	}
	for _, step := range result.Steps {
		if step.ReasoningContent != "" || len(step.ReasoningItems) != 0 || strings.Contains(step.Thought, privateContextCanary) {
			t.Fatal("private context reached a native SDK step")
		}
	}
}

func TestAgentPrivateContextCountsBeforeAdmission(t *testing.T) {
	var calls, admissions atomic.Int32
	caller := agentFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		writeAgentEnvelope(t, w, privateContextEnvelope("private-large", "inspect_inputs", `{"selection":{"limit":2}}`, map[string]any{"reasoning": strings.Repeat("p", 30_000)}))
	}, AgentOptions{RequireExplicitFinish: true, Admit: func(ctx context.Context, _ AgentCallRequest) (context.Context, func(AgentCallUsage) error, error) {
		admissions.Add(1)
		return ctx, func(AgentCallUsage) error { return nil }, nil
	}})
	request := privateContextRequest()
	response, err := caller.Call(context.Background(), request)
	if err != nil {
		t.Fatal("bounded first response rejected", err)
	}
	privateContextPublic(t, response)
	request = privateContextContinuation(request, response, "bounded page")
	if response, err := caller.Call(context.Background(), request); !errors.Is(err, ErrContextLimit) || response != nil {
		t.Fatal("private context did not consume the unchanged native context window", err)
	}
	if calls.Load() != 1 || admissions.Load() != 1 {
		t.Fatal("private context overflow reached admission or inference", calls.Load(), admissions.Load())
	}
}

func TestAgentPrivateContextSemanticByteBoundBeforeAdmission(t *testing.T) {
	var calls, admissions atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		index := calls.Add(1)
		if index > 3 {
			t.Error("combined private and public input exceeded the semantic byte bound before inference")
			writeAgentEnvelope(t, w, privateContextEnvelope("private-oversize-finish", "finish", `{"answer":"unexpected"}`, nil))
			return
		}
		id := []string{"private-bytes-1", "private-bytes-2", "private-bytes-3"}[index-1]
		writeAgentEnvelope(t, w, privateContextEnvelope(id, "inspect_inputs", `{"selection":{"limit":2}}`, map[string]any{"reasoning": strings.Repeat("p", 32<<10)}))
	}))
	t.Cleanup(server.Close)
	// The larger test backend separates the unchanged semantic byte bound from
	// the token window, so this negative cannot pass merely because 8k is full.
	caller, err := NewAgentCaller(config.LLMConfig{
		Enabled: true, Model: "fixture-local", APIKey: "fixture-key", BaseURL: server.URL + "/v1",
		MaxTokens: 256, ContextTokens: 65_536, Timeout: time.Second,
	}, AgentOptions{ContextTokens: 65_536, RequireExplicitFinish: true, Admit: func(ctx context.Context, _ AgentCallRequest) (context.Context, func(AgentCallUsage) error, error) {
		admissions.Add(1)
		return ctx, func(AgentCallUsage) error { return nil }, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	request := privateContextRequest()
	for range 3 {
		response, err := caller.Call(context.Background(), request)
		if err != nil {
			t.Fatal("individually bounded native context rejected", err)
		}
		privateContextPublic(t, response)
		request = privateContextContinuation(request, response, "bounded page")
	}
	request.Messages = append(request.Messages, spark.Message{Role: "user", Content: strings.Repeat("u", 33<<10)})
	if response, err := caller.Call(context.Background(), request); !errors.Is(err, ErrContextLimit) || response != nil {
		t.Fatal("private plus public input bypassed the 128KiB semantic bound", err)
	}
	if calls.Load() != 3 || admissions.Load() != 3 {
		t.Fatal("semantic byte overflow reached admission or inference", calls.Load(), admissions.Load())
	}
}

func TestAgentPrivateContextEscapedWireBoundBeforeAdmission(t *testing.T) {
	private := strings.Repeat("\x01", 32<<10)
	var calls, admissions atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		found := privateContextWire(t, r)
		index := calls.Add(1)
		if index > 2 {
			t.Error("escaped private wire overflow reached inference")
			writeAgentEnvelope(t, w, privateContextEnvelope("private-wire-overflow", "finish", `{"answer":"unexpected"}`, nil))
			return
		}
		if index == 1 && len(found) != 0 || index == 2 && (len(found) != 1 || found["private-wire-1"]["reasoning"] != private) {
			t.Error("bounded wire control lost exact private context")
		}
		id := []string{"private-wire-1", "private-wire-2"}[index-1]
		writeAgentEnvelope(t, w, privateContextEnvelope(id, "inspect_inputs", `{"selection":{"limit":2}}`, map[string]any{"reasoning": private}))
	}))
	t.Cleanup(server.Close)
	caller, err := NewAgentCaller(config.LLMConfig{
		Enabled: true, Model: "fixture-local", APIKey: "fixture-key", BaseURL: server.URL + "/v1",
		MaxTokens: 256, ContextTokens: 65_536, Timeout: time.Second,
	}, AgentOptions{ContextTokens: 65_536, RequireExplicitFinish: true, Admit: func(ctx context.Context, _ AgentCallRequest) (context.Context, func(AgentCallUsage) error, error) {
		admissions.Add(1)
		return ctx, func(AgentCallUsage) error { return nil }, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	request := privateContextRequest()
	request.Tools = append(request.Tools,
		spark.ToolDefinition{Name: "list_summary", InputSchema: json.RawMessage(`{"type":"object","properties":{}}`)},
		spark.ToolDefinition{Name: "count_records", InputSchema: json.RawMessage(`{"type":"object","properties":{}}`)})
	for index := range request.Tools {
		request.Tools[index].Description = strings.Repeat("\x01", 30<<10)
	}
	for range 2 {
		response, err := caller.Call(context.Background(), request)
		if err != nil {
			t.Fatal("individually bounded escaped HTTP control rejected", err)
		}
		privateContextPublic(t, response)
		request = privateContextContinuation(request, response, "bounded page")
	}
	// Raw semantic text and the honest token estimate still fit. Only JSON's
	// six-byte encoding of each U+0001 makes this third HTTP envelope too large.
	counter := spark.NewSimpleTokenCounter()
	estimate := counter.CountMessages(request.Messages) + spark.EstimateToolDefinitions(request.Tools) + 2*counter.Count(private) + request.MaxTokens + 16
	if estimate >= 65_536*9/10 || 2*len(private)+1024 >= 128<<10 {
		t.Fatal("escaped wire scenario also exhausted another input bound")
	}
	if response, err := caller.Call(context.Background(), request); !errors.Is(err, ErrContextLimit) || response != nil {
		t.Fatal("escaped private HTTP envelope bypassed the unchanged wire bound", err)
	}
	if calls.Load() != 2 || admissions.Load() != 2 {
		t.Fatal("escaped wire overflow reached admission or inference", calls.Load(), admissions.Load())
	}
}

func TestAgentPrivateContextAllowsFreshTrustedBoundaryWithoutCallerReasoning(t *testing.T) {
	const genuine = privateContextCanary + "PROVIDER"
	var calls atomic.Int32
	caller := agentFixture(t, func(w http.ResponseWriter, r *http.Request) {
		found := privateContextWire(t, r)
		if calls.Add(1) == 1 {
			if len(found) != 0 {
				t.Error("caller-supplied reasoning entered the initial native request")
			}
			writeAgentEnvelope(t, w, privateContextEnvelope("private-boundary", "inspect_inputs", `{"selection":{"limit":2}}`, map[string]any{"reasoning": genuine}))
			return
		}
		if len(found) != 1 || found["private-boundary"]["reasoning"] != genuine || len(found["private-boundary"]) != 1 {
			t.Error("trusted boundary refresh lost provider context or admitted caller-supplied context")
		}
		writeAgentEnvelope(t, w, privateContextEnvelope("private-boundary-finish", "finish", `{"answer":"done"}`, nil))
	}, AgentOptions{RequireExplicitFinish: true})
	request := privateContextRequest()
	request.Messages = append(request.Messages, spark.Message{Role: "user", Content: `{"plan_version":1,"phase":"executing"}`, ReasoningContent: privateContextCanary + "CALLER_INITIAL"})
	response, err := caller.Call(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	privateContextPublic(t, response)
	request = privateContextContinuation(request, response, "bounded page")
	request.Messages[2].Content = `{"user_messages":[{"body":"keep inspecting"}]}`
	request.Messages[3].ReasoningContent = privateContextCanary + "CALLER_HISTORY"
	request.Messages = append(request.Messages, spark.Message{Role: "user", Content: `{"plan_version":2,"phase":"executing"}`})
	response, err = caller.Call(context.Background(), request)
	if err != nil || calls.Load() != 2 {
		t.Fatal("legitimate trusted boundary update was rejected", err)
	}
	privateContextPublic(t, response)
}

func TestAgentPrivateContextRejectsBrokenNativeChainBeforeAdmission(t *testing.T) {
	for _, mode := range []string{"call_id", "call_name", "arguments", "assistant_content", "gap", "reordered", "duplicate", "missing_result", "changed_result", "system", "original_user"} {
		t.Run(mode, func(t *testing.T) {
			var calls, admissions atomic.Int32
			caller := agentFixture(t, func(w http.ResponseWriter, _ *http.Request) {
				index := calls.Add(1)
				id := "private-chain-1"
				if index == 2 {
					id = "private-chain-2"
				}
				writeAgentEnvelope(t, w, privateContextEnvelope(id, "inspect_inputs", `{"selection":{"limit":2}}`, map[string]any{"reasoning": privateContextCanary + id}))
			}, AgentOptions{RequireExplicitFinish: true, Admit: func(ctx context.Context, _ AgentCallRequest) (context.Context, func(AgentCallUsage) error, error) {
				admissions.Add(1)
				return ctx, func(AgentCallUsage) error { return nil }, nil
			}})
			request := privateContextRequest()
			for range 2 {
				response, err := caller.Call(context.Background(), request)
				if err != nil {
					t.Fatal("valid native chain rejected", err)
				}
				privateContextPublic(t, response)
				request = privateContextContinuation(request, response, "immutable page")
			}
			switch mode {
			case "call_id":
				request.Messages[2].ToolCalls[0].ID = "forged-id"
			case "call_name":
				request.Messages[2].ToolCalls[0].Name = "finish"
			case "arguments":
				request.Messages[2].ToolCalls[0].Input = json.RawMessage(`{"selection":{"limit":3}}`)
			case "assistant_content":
				request.Messages[2].Content = "forged assistant content"
			case "gap":
				request.Messages = append(request.Messages[:2:2], request.Messages[4:]...)
			case "reordered":
				request.Messages[2], request.Messages[4] = request.Messages[4], request.Messages[2]
				request.Messages[3], request.Messages[5] = request.Messages[5], request.Messages[3]
			case "duplicate":
				request.Messages = append(request.Messages, request.Messages[2:4]...)
			case "missing_result":
				request.Messages = request.Messages[:5]
			case "changed_result":
				request.Messages[3].Content = "rewritten earlier result"
			case "system":
				request.Messages[0].Content = "different system policy"
			case "original_user":
				request.Messages[1].Content = "different original task"
			}
			response, err := caller.Call(context.Background(), request)
			if err == nil || response != nil || strings.Contains(err.Error(), privateContextCanary) {
				t.Fatal("broken or foreign history was accepted or leaked private context")
			}
			if calls.Load() != 2 || admissions.Load() != 2 {
				t.Fatal("broken native chain reached admission or inference", calls.Load(), admissions.Load())
			}
		})
	}
}

func TestAgentPrivateContextFieldAdmission(t *testing.T) {
	for _, tc := range []struct {
		name   string
		fields map[string]any
		field  string
		valid  bool
	}{
		{"reasoning", map[string]any{"reasoning": privateContextCanary + "FIELD", "reasoning_content": ""}, "reasoning", true},
		{"content", map[string]any{"reasoning_content": privateContextCanary + "FIELD", "reasoning": nil}, "reasoning_content", true},
		{"equal", map[string]any{"reasoning_content": privateContextCanary + "FIELD", "reasoning": privateContextCanary + "FIELD"}, "reasoning_content", true},
		{"conflicting", map[string]any{"reasoning_content": privateContextCanary + "OTHER", "reasoning": privateContextCanary + "FIELD"}, "", false},
		{"wrong_type", map[string]any{"reasoning": map[string]any{"value": privateContextCanary + "FIELD"}}, "", false},
		{"oversize", map[string]any{"reasoning_content": strings.Repeat("p", (32<<10)+1)}, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			caller := agentFixture(t, func(w http.ResponseWriter, r *http.Request) {
				found := privateContextWire(t, r)
				if calls.Add(1) == 1 {
					writeAgentEnvelope(t, w, privateContextEnvelope("private-field", "inspect_inputs", `{"selection":{"limit":2}}`, tc.fields))
					return
				}
				if len(found) != 1 || found["private-field"][tc.field] != privateContextCanary+"FIELD" || len(found["private-field"]) != 1 {
					t.Error("provider field precedence or exact private value changed")
				}
				writeAgentEnvelope(t, w, privateContextEnvelope("private-field-finish", "finish", `{"answer":"done"}`, nil))
			}, AgentOptions{RequireExplicitFinish: true})
			request := privateContextRequest()
			response, err := caller.Call(context.Background(), request)
			if !tc.valid {
				if err == nil || response != nil || strings.Contains(err.Error(), privateContextCanary) || calls.Load() != 1 {
					t.Fatal("invalid private provider field was accepted or exposed")
				}
				return
			}
			if err != nil {
				t.Fatal("valid private provider field rejected", err)
			}
			privateContextPublic(t, response)
			response, err = caller.Call(context.Background(), privateContextContinuation(request, response, "bounded page"))
			if err != nil || calls.Load() != 2 {
				t.Fatal("admitted provider field failed round-trip", err)
			}
			privateContextPublic(t, response)
		})
	}
}

func TestAgentPrivateContextLifecycleClearsWithoutReplayingInference(t *testing.T) {
	for _, mode := range []string{"explicit_clear", "cancel", "admission_error", "settlement_error", "protocol_error", "native_finish"} {
		t.Run(mode, func(t *testing.T) {
			var calls, admissions, settlements atomic.Int32
			var fresh atomic.Bool
			stop := errors.New("synthetic admission or settlement failure")
			caller := agentFixture(t, func(w http.ResponseWriter, r *http.Request) {
				found := privateContextWire(t, r)
				index := calls.Add(1)
				if fresh.Load() {
					if len(found) != 0 {
						t.Error("ended private session contaminated a fresh interaction")
					}
					writeAgentEnvelope(t, w, privateContextEnvelope("private-fresh-finish", "finish", `{"answer":"fresh interaction complete"}`, nil))
					return
				}
				if index == 1 {
					writeAgentEnvelope(t, w, privateContextEnvelope("private-lifecycle", "inspect_inputs", `{"selection":{"limit":2}}`, map[string]any{"reasoning": privateContextCanary + "LIFECYCLE"}))
					return
				}
				if len(found) != 1 || found["private-lifecycle"]["reasoning"] != privateContextCanary+"LIFECYCLE" {
					t.Error("active continuation lost its private context")
				}
				if mode == "protocol_error" {
					writeAgentEnvelope(t, w, privateContextEnvelope("private-invalid", "inspect_inputs", `{"selection":{"limit":100}}`, map[string]any{"reasoning": privateContextCanary + "INVALID"}))
					return
				}
				writeAgentEnvelope(t, w, privateContextEnvelope("private-completed", "finish", `{"answer":"done"}`, map[string]any{"reasoning": privateContextCanary + "FINAL"}))
			}, AgentOptions{RequireExplicitFinish: true, Admit: func(ctx context.Context, _ AgentCallRequest) (context.Context, func(AgentCallUsage) error, error) {
				index := admissions.Add(1)
				if mode == "admission_error" && index == 2 {
					return nil, nil, stop
				}
				return ctx, func(AgentCallUsage) error {
					if settlements.Add(1) == 1 && mode == "settlement_error" {
						return stop
					}
					return nil
				}, nil
			}})
			request := privateContextRequest()
			response, err := caller.Call(context.Background(), request)
			if mode == "settlement_error" {
				if !errors.Is(err, stop) || response != nil {
					t.Fatal("failed settlement published a private continuation")
				}
			} else {
				if err != nil {
					t.Fatal("initial native call rejected", err)
				}
				privateContextPublic(t, response)
				request = privateContextContinuation(request, response, "saved result")
				switch mode {
				case "explicit_clear":
					caller.ClearPrivateContext()
				case "cancel":
					ctx, cancel := context.WithCancel(context.Background())
					cancel()
					if response, err := caller.Call(ctx, request); !errors.Is(err, context.Canceled) || response != nil {
						t.Fatal("cancelled continuation was accepted", err)
					}
				case "admission_error", "protocol_error":
					if response, err := caller.Call(context.Background(), request); err == nil || response != nil || strings.Contains(err.Error(), privateContextCanary) {
						t.Fatal("failed continuation was accepted or exposed private data")
					}
				case "native_finish":
					response, err := caller.Call(context.Background(), request)
					if err != nil {
						t.Fatal("genuine native finish rejected", err)
					}
					privateContextPublic(t, response)
				}
			}
			fresh.Store(true)
			response, err = caller.Call(context.Background(), privateContextRequest())
			if err != nil {
				t.Fatal("cleared session prevented a fresh interaction", err)
			}
			privateContextPublic(t, response)
			wantCalls := int32(2)
			if mode == "protocol_error" || mode == "native_finish" {
				wantCalls = 3
			}
			if calls.Load() != wantCalls {
				t.Fatal("session cleanup repeated inference", calls.Load(), wantCalls)
			}
		})
	}
}

func TestAgentPrivateContextStructuredCloneDoesNotShareOriginalSession(t *testing.T) {
	var calls atomic.Int32
	caller := agentFixture(t, func(w http.ResponseWriter, r *http.Request) {
		found := privateContextWire(t, r)
		switch calls.Add(1) {
		case 1:
			writeAgentEnvelope(t, w, privateContextEnvelope("private-original", "inspect_inputs", `{"selection":{"limit":2}}`, map[string]any{"reasoning": privateContextCanary + "ORIGINAL"}))
		case 2:
			if len(found) != 0 {
				t.Error("structured child inherited private parent history")
			}
			writeAgentEnvelope(t, w, privateContextEnvelope("private-child-finish", "finish", `{"status":"complete","items":[]}`, map[string]any{"reasoning": privateContextCanary + "CHILD"}))
		case 3:
			if len(found) != 1 || found["private-original"]["reasoning"] != privateContextCanary+"ORIGINAL" {
				t.Error("child finish or cleanup cleared or replaced the parent's private context")
			}
			writeAgentEnvelope(t, w, privateContextEnvelope("private-parent-finish", "finish", `{"answer":"done"}`, nil))
		default:
			t.Error("clone isolation repeated inference")
		}
	}, AgentOptions{RequireExplicitFinish: true})
	request := privateContextRequest()
	response, err := caller.Call(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	privateContextPublic(t, response)
	child := caller.WithStructuredFinish()
	childResponse, err := child.Call(context.Background(), structuredFinishRequest())
	if err != nil {
		t.Fatal("fresh structured child rejected", err)
	}
	privateContextPublic(t, childResponse)
	response, err = caller.Call(context.Background(), privateContextContinuation(request, response, "original saved result"))
	if err != nil || calls.Load() != 3 {
		t.Fatal("child session damaged its parent", err, calls.Load())
	}
	privateContextPublic(t, response)
}

func TestAgentPrivateContextConcurrentInitialCollisionKeepsActiveOwner(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	var calls, admissions atomic.Int32
	caller := agentFixture(t, func(w http.ResponseWriter, r *http.Request) {
		found := privateContextWire(t, r)
		if calls.Add(1) == 1 {
			close(entered)
			<-release
			writeAgentEnvelope(t, w, privateContextEnvelope("private-owner", "inspect_inputs", `{"selection":{"limit":2}}`, map[string]any{"reasoning": privateContextCanary + "OWNER"}))
			return
		}
		if len(found) != 1 || found["private-owner"]["reasoning"] != privateContextCanary+"OWNER" {
			t.Error("concurrent collision stole or cleared the active session")
		}
		writeAgentEnvelope(t, w, privateContextEnvelope("private-owner-finish", "finish", `{"answer":"done"}`, nil))
	}, AgentOptions{RequireExplicitFinish: true, Admit: func(ctx context.Context, _ AgentCallRequest) (context.Context, func(AgentCallUsage) error, error) {
		admissions.Add(1)
		return ctx, func(AgentCallUsage) error { return nil }, nil
	}})
	type callResult struct {
		response *spark.ChatResponse
		err      error
	}
	owner := make(chan callResult, 1)
	collision := make(chan callResult, 1)
	request := privateContextRequest()
	go func() {
		response, err := caller.Call(context.Background(), request)
		owner <- callResult{response, err}
	}()
	select {
	case <-entered:
	case result := <-owner:
		t.Fatal("owner failed before the first HTTP request", result.err)
	}
	started := make(chan struct{})
	go func() {
		close(started)
		response, err := caller.Call(context.Background(), request)
		collision <- callResult{response, err}
	}()
	<-started
	close(release)
	first := <-owner
	second := <-collision
	if first.err != nil || first.response == nil || second.err == nil || second.response != nil || calls.Load() != 1 || admissions.Load() != 1 {
		t.Fatal("independent initial request crossed an active private session", first.err, second.err, calls.Load(), admissions.Load())
	}
	privateContextPublic(t, first.response)
	response, err := caller.Call(context.Background(), privateContextContinuation(request, first.response, "owner's saved result"))
	if err != nil || calls.Load() != 2 || admissions.Load() != 2 {
		t.Fatal("rejected collision prevented the owner's continuation", err, calls.Load(), admissions.Load())
	}
	privateContextPublic(t, response)
}

func TestAgentPrivateContextCancellationDuringInferenceClearsSession(t *testing.T) {
	entered := make(chan struct{})
	var calls atomic.Int32
	caller := agentFixture(t, func(w http.ResponseWriter, r *http.Request) {
		found := privateContextWire(t, r)
		switch calls.Add(1) {
		case 1:
			writeAgentEnvelope(t, w, privateContextEnvelope("private-cancel", "inspect_inputs", `{"selection":{"limit":2}}`, map[string]any{"reasoning": privateContextCanary + "CANCEL"}))
		case 2:
			if len(found) != 1 || found["private-cancel"]["reasoning"] != privateContextCanary+"CANCEL" {
				t.Error("matched continuation lost context before cancellation")
			}
			close(entered)
			<-r.Context().Done()
		case 3:
			if len(found) != 0 {
				t.Error("cancelled inference leaked private context into a new interaction")
			}
			writeAgentEnvelope(t, w, privateContextEnvelope("private-after-cancel", "finish", `{"answer":"done"}`, nil))
		default:
			t.Error("cancelled inference was retried")
		}
	}, AgentOptions{RequireExplicitFinish: true})
	request := privateContextRequest()
	response, err := caller.Call(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		response, err := caller.Call(ctx, privateContextContinuation(request, response, "saved page"))
		if response != nil {
			done <- errors.New("cancelled call returned an assistant response")
			return
		}
		done <- err
	}()
	select {
	case <-entered:
	case err := <-done:
		t.Fatal("continuation failed before cancellable inference", err)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled inference lost cancellation", err)
	}
	response, err = caller.Call(context.Background(), privateContextRequest())
	if err != nil || calls.Load() != 3 {
		t.Fatal("cancelled inference prevented a fresh interaction", err, calls.Load())
	}
	privateContextPublic(t, response)
}

func TestAgentPrivateContextCancelledForeignCallPreservesActiveOwner(t *testing.T) {
	var calls atomic.Int32
	caller := agentFixture(t, func(w http.ResponseWriter, r *http.Request) {
		found := privateContextWire(t, r)
		if calls.Add(1) == 1 {
			writeAgentEnvelope(t, w, privateContextEnvelope("private-cancel-owner", "inspect_inputs", `{"selection":{"limit":2}}`, map[string]any{"reasoning": privateContextCanary + "CANCEL_OWNER"}))
			return
		}
		if len(found) != 1 || found["private-cancel-owner"]["reasoning"] != privateContextCanary+"CANCEL_OWNER" {
			t.Error("foreign cancellation erased another unfinished private chain")
		}
		writeAgentEnvelope(t, w, privateContextEnvelope("private-cancel-owner-finish", "finish", `{"answer":"done"}`, nil))
	}, AgentOptions{RequireExplicitFinish: true})
	request := privateContextRequest()
	response, err := caller.Call(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	foreign := privateContextRequest()
	foreign.Messages[1].Content = "an unrelated interaction"
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if response, err := caller.Call(ctx, foreign); !errors.Is(err, context.Canceled) || response != nil || calls.Load() != 1 {
		t.Fatal("cancelled foreign interaction dispatched inference", err, calls.Load())
	}
	response, err = caller.Call(context.Background(), privateContextContinuation(request, response, "owner page"))
	if err != nil || calls.Load() != 2 {
		t.Fatal("foreign cancellation prevented the legitimate continuation", err, calls.Load())
	}
	privateContextPublic(t, response)
}
