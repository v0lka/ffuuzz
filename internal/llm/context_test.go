package llm

import (
	"context"
	"errors"
	"strings"
	"testing"

	"ffuuzz/internal/config"
	"github.com/rs/zerolog"
	spark "github.com/v0lka/sp4rk/llm"
)

func TestAgentContextUsesFrozenBackendCapAndCanOnlyNarrow(t *testing.T) {
	cfg := config.LLMConfig{Enabled: true, Model: "context-fixture", BaseURL: "http://127.0.0.1:1/v1", MaxTokens: 256, ContextTokens: 8192}
	registry, err := NewRegistry(cfg, []config.LLMBackendConfig{{ID: "larger", Config: config.LLMConfig{Enabled: true, Model: "other-fixture", BaseURL: cfg.BaseURL, MaxTokens: 256, ContextTokens: 16384}}}, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		id              string
		requested, want int
	}{{"default", 0, 8192}, {"larger", 0, 16384}, {"default", 32768, 8192}, {"larger", 8192, 8192}} {
		caller, err := registry.Agent(test.id, AgentOptions{ContextTokens: test.requested})
		if err != nil || caller.ContextLimit() != test.want || caller.OutputLimit() != 256 {
			t.Fatal("agent raised or confused its frozen backend context", test, caller, err)
		}
	}
}

func TestAgentContextPreflightFailsBeforeAdmissionOrTransport(t *testing.T) {
	admissions := 0
	observed := AgentCallUsage{}
	caller, err := NewAgentCaller(config.LLMConfig{Enabled: true, Model: "context-fixture", BaseURL: "http://127.0.0.1:1/v1", MaxTokens: 256, ContextTokens: 2048}, AgentOptions{ContextTokens: 2048,
		Admit: func(context.Context, AgentCallRequest) (context.Context, func(AgentCallUsage) error, error) {
			admissions++
			return nil, nil, errors.New("unexpected model admission")
		}, UsageObserver: func(usage AgentCallUsage) { observed = usage }})
	if err != nil {
		t.Fatal(err)
	}
	request := agentRequest()
	request.Messages = []spark.Message{{Role: "user", Content: strings.Repeat("word ", 1800)}}
	response, err := caller.Call(context.Background(), request)
	if !errors.Is(err, ErrContextLimit) || response != nil || admissions != 0 || observed.Attempted || observed.InputTokens != 0 || observed.OutputTokens != 0 || !observed.Failed {
		t.Fatal("oversized context consumed admission or lost its safe typed cause", response, err, admissions, observed)
	}
	var category interface{ ModelFailureCode() string }
	if !errors.As(err, &category) || category.ModelFailureCode() != "MODEL_CONTEXT_LIMIT" {
		t.Fatal("context failure cannot cross the consumer-owned diagnostic boundary", err)
	}
}
