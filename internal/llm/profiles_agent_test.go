package llm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/config"
	"ffuuzz/internal/triage"
	"github.com/rs/zerolog"
	spark "github.com/v0lka/sp4rk/llm"
)

// Agent callers retain the same selected connection while their completion
// policy stays independent of existing text-only workflows.
func TestRegistryAgentProfileIsolation(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var req struct {
			Model string            `json:"model"`
			Tools []json.RawMessage `json:"tools"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		if req.Model != "frozen-local" || r.Header.Get("Authorization") != "Bearer PRIVATE_LOCAL_KEY" {
			t.Error("agent caller lost the selected profile")
		}
		w.Header().Set("Content-Type", "application/json")
		if len(req.Tools) > 0 {
			_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"tool_calls","message":{"role":"assistant","content":null,"tool_calls":[{"id":"finish-1","type":"function","function":{"name":"finish","arguments":"{\"answer\":\"done\"}"}}]}}]}`))
			return
		}
		_ = json.NewEncoder(w).Encode(providerEnvelope("openai", "Description from existing workflow.", "stop"))
	}))
	defer server.Close()
	named := []config.LLMBackendConfig{{ID: "studio", Config: config.LLMConfig{
		Enabled: true, Model: "frozen-local", BaseURL: server.URL + "/v1", APIKey: "PRIVATE_LOCAL_KEY", Timeout: time.Second,
	}}, {ID: "paused"}}
	r, err := NewRegistry(config.LLMConfig{}, named, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	named[0].Config.BaseURL = "https://changed.invalid"
	named[0].Config.APIKey = "changed"
	caller, err := r.Agent("studio", AgentOptions{ContextTokens: 8192, RequireExplicitFinish: true})
	if err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 0 || caller.ModelIdentity() != "openai/frozen-local" {
		t.Fatal("agent construction performed discovery or changed identity")
	}
	response, err := caller.Call(context.Background(), spark.ChatRequest{
		Messages: []spark.Message{{Role: "user", Content: "Synthetic fixture."}}, MaxTokens: 64,
		Tools: []spark.ToolDefinition{{Name: "finish", Description: "Finish", InputSchema: json.RawMessage(`{"type":"object","properties":{"answer":{"type":"string"}},"required":["answer"]}`)}},
	})
	if err != nil || response == nil || len(response.Message.ToolCalls) != 1 {
		t.Fatalf("agent tool response failed: %v", err)
	}
	p, err := r.Get("studio")
	if err != nil {
		t.Fatal(err)
	}
	text, err := p.GenerateDescription(context.Background(), triage.LLMDescriptionRequest{})
	if err != nil || text != "Description from existing workflow." || calls.Load() != 2 {
		t.Fatalf("agent policy leaked into the existing text caller: %v", err)
	}
	for _, id := range []string{"", "default", "paused", "missing", "PRIVATE_UNKNOWN"} {
		if p, err := r.Agent(id, AgentOptions{ContextTokens: 8192}); p != nil || err != ErrBackendUnavailable || strings.Contains(err.Error(), "PRIVATE_") {
			t.Fatal("unknown or disabled agent profile accepted or disclosed")
		}
	}
	if p, err := (*Registry)(nil).Agent("studio", AgentOptions{ContextTokens: 8192}); p != nil || err != ErrBackendUnavailable {
		t.Fatal("nil registry accepted an agent")
	}
}
