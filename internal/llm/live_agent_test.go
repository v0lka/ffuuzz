package llm

import (
	"context"
	"io"
	"log/slog"
	"os"
	"strconv"
	"testing"
	"time"

	"ffuuzz/internal/config"
	"github.com/v0lka/sp4rk/agent"
	spark "github.com/v0lka/sp4rk/llm"
	"github.com/v0lka/sp4rk/memory"
	"github.com/v0lka/sp4rk/tools"
)

// This opt-in protocol check uses synthetic data and a local read-only stub.
// It performs no target traffic and does not establish agent decision quality.
func TestLiveLocalAgentToolCompatibility(t *testing.T) {
	if os.Getenv("FFUUZZ_LIVE_AGENT_TEST") != "1" {
		t.Skip("set FFUUZZ_LIVE_AGENT_TEST=1 for explicit local tool compatibility acceptance")
	}
	endpoint := os.Getenv("FFUUZZ_LIVE_LLM_BASE_URL")
	modelName := os.Getenv("FFUUZZ_LIVE_LLM_MODEL")
	contextTokens, err := strconv.Atoi(os.Getenv("FFUUZZ_LIVE_LLM_CONTEXT_TOKENS"))
	if endpoint == "" || modelName == "" || err != nil {
		t.Fatal("live agent acceptance requires explicit local endpoint, model and context limit")
	}
	var calls int
	caller, err := NewAgentCaller(config.LLMConfig{
		Enabled: true, BaseURL: endpoint, Model: modelName,
		APIKey: os.Getenv("FFUUZZ_LIVE_LLM_API_KEY"), MaxTokens: 1024, ContextTokens: contextTokens, Timeout: time.Minute,
	}, AgentOptions{ContextTokens: contextTokens, RequireExplicitFinish: true, UsageObserver: func(usage AgentCallUsage) {
		if usage.Attempted {
			calls++
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	registry := tools.NewToolRegistry()
	read := &agentReadTool{}
	registry.Register(read)
	executor := agent.NewExecutor(caller, registry, 4)
	executor.SetLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))
	window := memory.NewContextWindow(memory.ContextWindowConfig{
		SystemPrompt: "This is a synthetic tool protocol test. Call inspect_inputs once with selection.limit=1. After observing its result, call finish with answer exactly fixture complete. Use native tools. No other actions are needed.",
		ModelMeta:    spark.ModelMetadata{ContextWindow: contextTokens, OutputLimit: 1024},
		Tracker:      spark.NewContextTokenTracker(spark.NewSimpleTokenCounter()),
	})
	window.SetTask("Inspect the synthetic selection and finish the protocol test.")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	result, err := executor.Run(ctx, registry.List(), window)
	if err != nil {
		t.Fatal("local model tool protocol failed", err)
	}
	if result == nil || !result.Finished || result.Output != "fixture complete" || read.calls.Load() != 1 {
		t.Fatal("local model did not complete the required native tool sequence")
	}
	t.Logf("synthetic native tool sequence passed with %d model calls", calls)
}
