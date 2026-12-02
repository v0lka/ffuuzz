package llm

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"

	"ffuuzz/internal/config"
	spark "github.com/v0lka/sp4rk/llm"
)

// Exercise the actual provider transport: the host changes only the current
// catalog, while the model's native call and exact private history survive.
func TestAgentDeferredFinishNativeWireAndPrivateHistory(t *testing.T) {
	const arguments = `{ "selection" : { "limit" : 2 } }`
	const private = privateContextCanary + "DEFERRED_FINISH"
	var calls, admitted, settled atomic.Int32
	caller := agentFixture(t, func(w http.ResponseWriter, r *http.Request) {
		var wire map[string]any
		if err := json.NewDecoder(r.Body).Decode(&wire); err != nil {
			t.Error(err)
			return
		}
		if wire["tool_choice"] != "required" || wire["parallel_tool_calls"] != false {
			t.Error("deferred native completion weakened the wire tool policy")
		}
		definitions, ok := wire["tools"].([]any)
		if !ok {
			t.Error("missing native tool catalog")
			return
		}
		messages, ok := wire["messages"].([]any)
		if !ok {
			t.Error("missing native messages")
			return
		}
		switch calls.Add(1) {
		case 1:
			if len(definitions) != 1 || definitions[0].(map[string]any)["function"].(map[string]any)["name"] != "delegate_role" || len(messages) != 2 {
				t.Error("host's deferred catalog or initial history changed")
			}
			writeAgentEnvelope(t, w, privateContextEnvelope("delegate-native", "delegate_role", arguments, map[string]any{"reasoning_content": private}))
		case 2:
			if len(definitions) != 1 || definitions[0].(map[string]any)["function"].(map[string]any)["name"] != "finish" || len(messages) != 4 {
				t.Error("host's restored catalog or complete history changed")
				return
			}
			assistant := messages[2].(map[string]any)
			call := assistant["tool_calls"].([]any)[0].(map[string]any)
			function := call["function"].(map[string]any)
			result := messages[3].(map[string]any)
			if assistant["role"] != "assistant" || assistant["reasoning_content"] != private || assistant["reasoning"] != nil || call["id"] != "delegate-native" || function["name"] != "delegate_role" || function["arguments"] != arguments || result["role"] != "tool" || result["tool_call_id"] != "delegate-native" || result["content"] != "role settled" {
				t.Error("deferred phase lost native identity, exact arguments, private field or tool acknowledgment")
			}
			writeAgentEnvelope(t, w, privateContextEnvelope("finish-native", "finish", `{"answer":"grounded result"}`, nil))
		default:
			t.Error("provider call repeated")
		}
	}, AgentOptions{RequireExplicitFinish: true, AllowDeferredFinish: true, Admit: func(ctx context.Context, _ AgentCallRequest) (context.Context, func(AgentCallUsage) error, error) {
		admitted.Add(1)
		return ctx, func(usage AgentCallUsage) error {
			settled.Add(1)
			if !usage.Attempted || usage.Failed || usage.Estimated || usage.InputTokens != 35 || usage.OutputTokens != 12 {
				t.Error("deferred native call changed usage settlement")
			}
			return nil
		}, nil
	}})
	request := privateContextRequest()
	request.Tools[0].Name = "delegate_role"
	fullCatalog := request.Tools
	request.Tools = request.Tools[:1]
	response, err := caller.Call(context.Background(), request)
	if err != nil || response == nil || len(response.Message.ToolCalls) != 1 || response.Message.ToolCalls[0].Name != "delegate_role" || response.Message.ToolCalls[0].ID != "delegate-native" || string(response.Message.ToolCalls[0].Input) != arguments {
		t.Fatal("strict deferred native action failed", err)
	}
	privateContextPublic(t, response)
	request = privateContextContinuation(request, response, "role settled")
	// Settled reporting restores finish and retires the current delegation
	// capability. Its genuine historical call must still round-trip unchanged.
	request.Tools = fullCatalog[1:]
	response, err = caller.Call(context.Background(), request)
	if err != nil || response == nil || len(response.Message.ToolCalls) != 1 || response.Message.ToolCalls[0].Name != "finish" || response.Message.ToolCalls[0].ID != "finish-native" {
		t.Fatal("restored native finish failed", err)
	}
	privateContextPublic(t, response)
	if calls.Load() != 2 || admitted.Load() != 2 || settled.Load() != 2 {
		t.Fatal("deferred phase retried or skipped shared admission", calls.Load(), admitted.Load(), settled.Load())
	}
}

func TestAgentDeferredFinishRejectsRetiredDelegation(t *testing.T) {
	var calls atomic.Int32
	caller := agentFixture(t, func(w http.ResponseWriter, r *http.Request) {
		var wire struct {
			ToolChoice string `json:"tool_choice"`
			Tools      []struct {
				Function struct{ Name string } `json:"function"`
			} `json:"tools"`
		}
		if json.NewDecoder(r.Body).Decode(&wire) != nil || wire.ToolChoice != "required" || len(wire.Tools) != 1 || wire.Tools[0].Function.Name != "finish" {
			t.Error("settled phase did not advertise the exact strict catalog")
		}
		calls.Add(1)
		writeAgentEnvelope(t, w, agentEnvelope("delegate_role", `{"selection":{"limit":2}}`))
	}, AgentOptions{RequireExplicitFinish: true, AllowDeferredFinish: true})
	request := agentRequest()
	request.Tools[0].Name = "delegate_role"
	request.Tools = request.Tools[1:]
	response, err := caller.Call(context.Background(), request)
	if !errors.Is(err, ErrAgentProtocol) || response != nil || calls.Load() != 1 {
		t.Fatal("provider returned a retired delegation capability", err, calls.Load())
	}
}

func TestAgentDeferredFinishRejectsUnadvertisedFinishAndText(t *testing.T) {
	for _, mode := range []string{"unadvertised_finish", "plain_text"} {
		t.Run(mode, func(t *testing.T) {
			var calls atomic.Int32
			var usage AgentCallUsage
			caller := agentFixture(t, func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				if mode == "unadvertised_finish" {
					writeAgentEnvelope(t, w, agentEnvelope("finish", `{"answer":"too early"}`))
					return
				}
				writeAgentEnvelope(t, w, map[string]any{"choices": []any{map[string]any{"finish_reason": "stop", "message": map[string]any{"role": "assistant", "content": "too early"}}}})
			}, AgentOptions{RequireExplicitFinish: true, AllowDeferredFinish: true, UsageObserver: func(observed AgentCallUsage) { usage = observed }})
			request := agentRequest()
			request.Tools = request.Tools[:1]
			response, err := caller.Call(context.Background(), request)
			want := ErrAgentProtocol
			if mode == "plain_text" {
				want = ErrAgentToolMissing
			}
			if !errors.Is(err, want) || response != nil || calls.Load() != 1 || !usage.Attempted || !usage.Failed {
				t.Fatal("unadvertised completion escaped transport before host acknowledgment", err, calls.Load(), usage)
			}
		})
	}
}

func TestAgentDeferredFinishRejectsEmptyCatalogAndStructuredChildBeforeAdmission(t *testing.T) {
	for _, mode := range []string{"empty_catalog", "structured_child"} {
		t.Run(mode, func(t *testing.T) {
			var calls, admitted atomic.Int32
			var usage AgentCallUsage
			caller := agentFixture(t, func(http.ResponseWriter, *http.Request) { calls.Add(1) }, AgentOptions{
				RequireExplicitFinish: true, AllowDeferredFinish: true,
				Admit: func(ctx context.Context, _ AgentCallRequest) (context.Context, func(AgentCallUsage) error, error) {
					admitted.Add(1)
					return ctx, nil, nil
				},
				UsageObserver: func(observed AgentCallUsage) { usage = observed },
			})
			request := agentRequest()
			request.Tools = nil
			if mode == "structured_child" {
				child := caller.WithStructuredFinish().(*AgentCaller)
				if !caller.options.AllowDeferredFinish || child.options.AllowDeferredFinish || child.private == caller.private {
					t.Fatal("structured clone mutated or inherited Planner capabilities")
				}
				caller = child
				request = structuredFinishRequest()
				request.Tools = request.Tools[:1]
			}
			response, err := caller.Call(context.Background(), request)
			if err == nil || response != nil || calls.Load() != 0 || admitted.Load() != 0 || usage.Attempted || !usage.Failed {
				t.Fatal("invalid deferred catalog consumed admission or reached the provider", err, calls.Load(), admitted.Load(), usage)
			}
		})
	}
}

func TestAgentDeferredFinishRequiresStrictConfiguration(t *testing.T) {
	caller, err := NewAgentCaller(config.LLMConfig{Enabled: true, Model: "fixture-local", MaxTokens: 256}, AgentOptions{ContextTokens: 8192, AllowDeferredFinish: true})
	if err == nil || caller != nil {
		t.Fatal("deferred finish accepted without strict native completion")
	}
}

func TestAgentDeferredFinishConcurrentPolicyAndOptionsIsolation(t *testing.T) {
	var calls, admitted, settled, observed atomic.Int32
	options := AgentOptions{RequireExplicitFinish: true, AllowDeferredFinish: true,
		Admit: func(ctx context.Context, _ AgentCallRequest) (context.Context, func(AgentCallUsage) error, error) {
			admitted.Add(1)
			return ctx, func(AgentCallUsage) error { settled.Add(1); return nil }, nil
		},
		UsageObserver: func(AgentCallUsage) { observed.Add(1) },
	}
	caller := agentFixture(t, func(w http.ResponseWriter, r *http.Request) {
		var wire struct {
			ToolChoice json.RawMessage            `json:"tool_choice"`
			Messages   []struct{ Content string } `json:"messages"`
			Tools      []json.RawMessage          `json:"tools"`
		}
		if json.NewDecoder(r.Body).Decode(&wire) != nil || len(wire.Messages) != 1 {
			t.Error("invalid concurrent request")
			return
		}
		calls.Add(1)
		switch wire.Messages[0].Content {
		case "deferred":
			if string(wire.ToolChoice) != `"required"` || len(wire.Tools) != 1 {
				t.Error("deferred strict policy leaked between calls")
			}
			writeAgentEnvelope(t, w, agentEnvelope("inspect_inputs", `{"selection":{"limit":2}}`))
		case "structured":
			if string(wire.ToolChoice) != `"required"` || len(wire.Tools) != 2 {
				t.Error("structured child lost strict policy")
			}
			writeAgentEnvelope(t, w, agentEnvelope("finish", `{"status":"complete","items":[]}`))
		case "auxiliary":
			if len(wire.ToolChoice) != 0 || len(wire.Tools) != 0 {
				t.Error("deferred primary policy leaked into auxiliary call")
			}
			writeAgentEnvelope(t, w, map[string]any{"choices": []any{map[string]any{"finish_reason": "stop", "message": map[string]any{"role": "assistant", "content": "auxiliary result"}}}})
		default:
			t.Error("invalid structured child reached transport")
		}
	}, options)
	child := caller.WithStructuredFinish().(*AgentCaller)
	// Configuration is copied into the connection; later caller-owned changes
	// must not toggle a shared transport or its existing structured clone.
	options.AllowDeferredFinish, options.RequireExplicitFinish = false, false
	var group sync.WaitGroup
	for index := range 16 {
		group.Go(func() {
			connection, request := caller, agentRequest()
			mode := index % 4
			switch mode {
			case 0:
				request.Messages[0].Content, request.Tools = "deferred", request.Tools[:1]
			case 1:
				connection, request = child, structuredFinishRequest()
				request.Messages[0].Content = "structured"
			case 2:
				request.Messages[0].Content, request.Tools, request.CallPurpose = "auxiliary", nil, spark.CallPurposeSummarization
			case 3:
				connection, request = child, structuredFinishRequest()
				request.Messages[0].Content, request.Tools = "invalid_child", request.Tools[:1]
			}
			response, err := connection.Call(context.Background(), request)
			if mode == 3 {
				if err == nil || response != nil {
					t.Error("structured child inherited deferred finish")
				}
				return
			}
			if err != nil || response == nil || mode == 2 && response.Message.Content != "auxiliary result" || mode != 2 && len(response.Message.ToolCalls) != 1 {
				t.Error("concurrent call changed immutable native completion policy", err)
			}
		})
	}
	group.Wait()
	if calls.Load() != 12 || admitted.Load() != 12 || settled.Load() != 12 || observed.Load() != 16 || !caller.options.AllowDeferredFinish || !caller.options.RequireExplicitFinish || child.options.AllowDeferredFinish {
		t.Fatal("concurrent deferred calls mutated configuration, retried or skipped accounting", calls.Load(), admitted.Load(), settled.Load(), observed.Load())
	}
}
