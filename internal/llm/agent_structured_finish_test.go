package llm

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	spark "github.com/v0lka/sp4rk/llm"
)

func structuredFinishRequest() spark.ChatRequest {
	request := agentRequest()
	request.Tools[1].InputSchema = json.RawMessage(`{"type":"object","properties":{"status":{"type":"string","enum":["complete"]},"items":{"type":"array","maxItems":2,"items":{"type":"integer"}}},"required":["status","items"]}`)
	return request
}

func TestStructuredFinishCallerIsImmutableAndKeepsNativeInput(t *testing.T) {
	const raw = `{ "status" : "complete", "items" : [1] }`
	var attempts, observed, admitted, settled atomic.Int32
	caller := agentFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		attempts.Add(1)
		writeAgentEnvelope(t, w, agentEnvelope("finish", raw))
	}, AgentOptions{RequireExplicitFinish: true, Admit: func(ctx context.Context, request AgentCallRequest) (context.Context, func(AgentCallUsage) error, error) {
		admitted.Add(1)
		if request.ModelIdentity != "openai/fixture-local" || request.OutputTokens != 128 || request.InputTokens <= 0 {
			t.Error("structured child changed model admission")
		}
		return ctx, func(AgentCallUsage) error { settled.Add(1); return nil }, nil
	}, UsageObserver: func(usage AgentCallUsage) {
		observed.Add(1)
		if !usage.Attempted || usage.Estimated || usage.InputTokens != 35 || usage.OutputTokens != 12 {
			t.Error("structured finish lost actual usage")
		}
	}})
	child, ok := caller.WithStructuredFinish().(*AgentCaller)
	if !ok || child == caller || caller.structuredFinish || !child.structuredFinish ||
		child.ModelIdentity() != caller.ModelIdentity() || child.ContextLimit() != caller.ContextLimit() || child.OutputLimit() != caller.OutputLimit() {
		t.Fatal("structured child did not preserve immutable model configuration")
	}
	var group sync.WaitGroup
	for index := range 8 {
		group.Go(func() {
			connection := caller
			if index%2 == 0 {
				connection = child
			}
			response, err := connection.Call(context.Background(), structuredFinishRequest())
			if index%2 != 0 {
				if !errors.Is(err, ErrAgentArguments) || response != nil {
					t.Error("child mode changed original answer-string caller")
				}
				return
			}
			if err != nil || response == nil || len(response.Message.ToolCalls) != 1 {
				t.Error("genuine structured native finish rejected", err)
				return
			}
			call := response.Message.ToolCalls[0]
			if call.ID != "call-1" || call.Name != "finish" || string(call.Input) != raw || response.StopReason != "tool_use" {
				t.Error("native identity or exact argument bytes changed")
			}
		})
	}
	group.Wait()
	if attempts.Load() != 8 || observed.Load() != 8 || admitted.Load() != 8 || settled.Load() != 8 {
		t.Fatal("finish connection retried or skipped admission, settlement or usage observation")
	}
}

func TestStructuredFinishStillRequiresRealValidatedNativeCall(t *testing.T) {
	for _, mode := range []string{"printed_protocol", "plain_json", "wrong_type", "missing_field", "unknown_field", "duplicates", "oversize", "legacy_answer", "empty_object"} {
		t.Run(mode, func(t *testing.T) {
			var attempts atomic.Int32
			caller := agentFixture(t, func(w http.ResponseWriter, _ *http.Request) {
				attempts.Add(1)
				raw := `{"status":"complete","items":[]}`
				switch mode {
				case "wrong_type":
					raw = `{"status":"complete","items":null}`
				case "missing_field":
					raw = `{"status":"complete"}`
				case "unknown_field":
					raw = `{"status":"complete","items":[],"extra":true}`
				case "duplicates":
					raw = `{"status":"complete","status":"complete","items":[]}`
				case "oversize":
					raw = `{"status":"` + strings.Repeat("x", maxAgentTextBytes) + `","items":[]}`
				case "legacy_answer":
					raw = `{"answer":"{\"status\":\"complete\",\"items\":[]}"}`
				case "empty_object":
					raw = `{}`
				}
				envelope := agentEnvelope("finish", raw)
				if mode == "printed_protocol" || mode == "plain_json" {
					choice := envelope["choices"].([]any)[0].(map[string]any)
					message := choice["message"].(map[string]any)
					choice["finish_reason"], message["tool_calls"] = "stop", []any{}
					message["content"] = raw
					if mode == "printed_protocol" {
						message["content"] = "<|channel|>final <|constrain|>commentary to=functions.finish<|message|>" + raw
					}
				}
				writeAgentEnvelope(t, w, envelope)
			}, AgentOptions{})
			if response, err := caller.WithStructuredFinish().Call(context.Background(), structuredFinishRequest()); err == nil || response != nil {
				t.Fatal("invalid finish admitted")
			}
			if attempts.Load() != 1 {
				t.Fatal("failed finish was retried")
			}
		})
	}
}
