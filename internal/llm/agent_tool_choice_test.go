package llm

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	spark "github.com/v0lka/sp4rk/llm"
)

// One endpoint and original connection are shared by permissive, structured
// primary and structured auxiliary calls. The required-tool wire policy must
// remain local to the individual call, including concurrent cloned callers.
func TestAgentToolChoiceIsolatedAcrossConcurrentPurposesAndStructuredClones(t *testing.T) {
	var calls, observations atomic.Int32
	caller := agentFixture(t, func(w http.ResponseWriter, r *http.Request) {
		var wire struct {
			ToolChoice json.RawMessage            `json:"tool_choice"`
			Messages   []struct{ Content string } `json:"messages"`
		}
		if json.NewDecoder(r.Body).Decode(&wire) != nil || len(wire.Messages) != 1 {
			t.Error("invalid concurrent wire request")
			return
		}
		calls.Add(1)
		mode := wire.Messages[0].Content
		if mode == "structured_primary" {
			if string(wire.ToolChoice) != `"required"` {
				t.Error("structured native call omitted required tool choice")
			}
			writeAgentEnvelope(t, w, agentEnvelope("finish", `{"status":"complete","items":[]}`))
			return
		}
		if len(wire.ToolChoice) != 0 {
			t.Error("required tool choice leaked to a permissive or auxiliary call")
		}
		if mode == "structured_auxiliary" {
			writeAgentEnvelope(t, w, map[string]any{"choices": []any{map[string]any{"finish_reason": "stop", "message": map[string]any{"role": "assistant", "content": "Auxiliary text"}}}})
			return
		}
		if mode != "permissive_primary" {
			t.Error("unexpected owned fixture mode")
		}
		writeAgentEnvelope(t, w, agentEnvelope("finish", `{"answer":"Original string contract"}`))
	}, AgentOptions{UsageObserver: func(usage AgentCallUsage) {
		observations.Add(1)
		if !usage.Attempted || usage.Failed {
			t.Error("per-call tool policy changed exchange accounting")
		}
	}})
	child := caller.WithStructuredFinish().(*AgentCaller)
	var group sync.WaitGroup
	for index := range 18 {
		group.Go(func() {
			connection, request := caller, agentRequest()
			mode := "permissive_primary"
			if index%3 != 0 {
				connection, request = child, structuredFinishRequest()
				mode = "structured_primary"
			}
			if index%3 == 2 {
				mode, request.CallPurpose = "structured_auxiliary", spark.CallPurposeSummarization
			}
			request.Messages[0].Content = mode
			response, err := connection.Call(context.Background(), request)
			if err != nil || response == nil {
				t.Error("concurrent purpose or clone policy mixed", err)
				return
			}
			if mode == "structured_auxiliary" {
				if response.Message.Content != "Auxiliary text" || len(response.Message.ToolCalls) != 0 {
					t.Error("auxiliary call inherited native completion")
				}
			} else if len(response.Message.ToolCalls) != 1 || response.Message.ToolCalls[0].ID != "call-1" || response.Message.ToolCalls[0].Name != "finish" || mode == "permissive_primary" && !strings.Contains(string(response.Message.ToolCalls[0].Input), "Original string contract") {
				t.Error("native call identity or original finish contract changed")
			}
		})
	}
	group.Wait()
	if calls.Load() != 18 || observations.Load() != 18 || caller.options.RequireExplicitFinish || !child.options.RequireExplicitFinish {
		t.Fatal("wire policy retried or mutated caller configuration", calls.Load(), observations.Load())
	}
}
