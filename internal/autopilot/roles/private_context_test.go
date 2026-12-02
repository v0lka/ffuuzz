package roles

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"ffuuzz/internal/autopilot/contract"
	"github.com/v0lka/sp4rk/agent"
	spark "github.com/v0lka/sp4rk/llm"
	"github.com/v0lka/sp4rk/tools"
)

type privateContextCaller struct {
	runnerCallerFunc
	clears     atomic.Int32
	clearPanic bool
}

func (c *privateContextCaller) ClearPrivateContext() {
	c.clears.Add(1)
	if c.clearPanic {
		panic("PRIVATE_CONTEXT_CLEAR_PANIC")
	}
}

func TestRunnerClearsPrivateContextOnEveryExit(t *testing.T) {
	for _, scenario := range []string{"finished", "provider_error", "invalid_result", "call_limit", "cancelled_call", "already_cancelled", "invalid_request", "nil_context", "caller_panic", "clear_panic"} {
		t.Run(scenario, func(t *testing.T) {
			req, answer := runnerFixture(t, "recon")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			calls, effects := 0, 0
			caller := &privateContextCaller{clearPanic: scenario == "clear_panic"}
			caller.runnerCallerFunc = func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
				calls++
				if caller.clears.Load() != 0 {
					t.Error("private state was cleared while native execution was active")
				}
				switch scenario {
				case "provider_error":
					return nil, errors.New("PRIVATE_PROVIDER_ERROR")
				case "invalid_result":
					return runnerFinishResponse(t, `{}`), nil
				case "call_limit":
					return runnerResponse("inspect_inputs", []byte(fmt.Sprintf(`{"page":%d}`, calls))), nil
				case "cancelled_call":
					cancel()
					return nil, context.Canceled
				case "caller_panic":
					panic("PRIVATE_CALLER_PANIC")
				}
				return runnerFinishResponse(t, answer), nil
			}
			req.Caller = caller
			switch scenario {
			case "call_limit":
				req.Profile.MaxSteps = 2
				req.Tools = []tools.Tool{runnerReadTool("inspect_inputs", func(context.Context, json.RawMessage) (tools.ToolResult, error) {
					effects++
					return tools.ToolResult{Content: "A bounded factual observation without a finish."}, nil
				})}
			case "already_cancelled":
				cancel()
			case "invalid_request":
				req.Input = []byte(`{}`)
			}
			runCtx := ctx
			if scenario == "nil_context" {
				runCtx = nil
			}
			result, err := Run(runCtx, req)
			if caller.clears.Load() != 1 {
				t.Fatal("native caller was not cleared exactly once", caller.clears.Load())
			}
			if scenario == "finished" {
				if err != nil || result == nil || calls != 1 {
					t.Fatal("cleanup changed valid native completion", result, err, calls)
				}
				return
			}
			if err == nil || result != nil || strings.Contains(err.Error(), "PRIVATE_") {
				t.Fatal("failed execution leaked private text or published a result", result, err)
			}
			if scenario == "already_cancelled" || scenario == "invalid_request" || scenario == "nil_context" {
				if calls != 0 {
					t.Fatal("invalid/cancelled request reached model", calls)
				}
			} else if scenario == "call_limit" {
				if calls != 2 || effects != 2 {
					t.Fatal("cleanup altered native call limit", calls, effects)
				}
			} else if calls != 1 {
				t.Fatal("failed request was retried", calls)
			}
			if (scenario == "already_cancelled" || scenario == "cancelled_call") && !errors.Is(err, context.Canceled) {
				t.Fatal("cleanup lost cancellation identity", err)
			}
			if scenario == "clear_panic" && !errors.Is(err, contract.ErrInvalid) {
				t.Fatal("cleanup panic escaped the runner guard", err)
			}
		})
	}
}

type privateContextFactory struct {
	*privateContextCaller
	clone  agent.LLMCaller
	clones int
}

func (f *privateContextFactory) WithStructuredFinish() agent.LLMCaller {
	f.clones++
	return f.clone
}

type privateContextIdentityCaller struct {
	*privateContextCaller
	identity string
}

func (c *privateContextIdentityCaller) ModelIdentity() string { return c.identity }

func TestRunnerClearsActualStructuredCloneInsteadOfFactory(t *testing.T) {
	for _, scenario := range []string{"finished", "invalid_result", "invalid_clone_identity"} {
		t.Run(scenario, func(t *testing.T) {
			req, answer := runnerFixture(t, "recon")
			originalCalls, cloneCalls := 0, 0
			original := &privateContextCaller{runnerCallerFunc: func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
				originalCalls++
				return nil, contract.ErrInvalid
			}}
			clone := &privateContextCaller{runnerCallerFunc: func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
				cloneCalls++
				if scenario == "invalid_result" {
					return runnerResponse("finish", []byte(`{}`)), nil
				}
				return runnerResponse("finish", []byte(answer)), nil
			}}
			factory := &privateContextFactory{privateContextCaller: original, clone: clone}
			if scenario == "invalid_clone_identity" {
				factory.clone = &privateContextIdentityCaller{privateContextCaller: clone, identity: "openai/other-model"}
			}
			req.Caller = factory
			result, err := Run(context.Background(), req)
			if factory.clones != 1 || originalCalls != 0 || original.clears.Load() != 0 || clone.clears.Load() != 1 {
				t.Fatal("cleanup targeted the factory rather than its actual native clone", factory.clones, originalCalls, original.clears.Load(), clone.clears.Load())
			}
			if scenario == "finished" {
				if err != nil || result == nil || cloneCalls != 1 {
					t.Fatal("clone completion failed", result, err, cloneCalls)
				}
			} else if result != nil || !errors.Is(err, contract.ErrInvalid) || scenario == "invalid_clone_identity" && cloneCalls != 0 {
				t.Fatal("invalid clone/result was accepted", result, err, cloneCalls)
			}
		})
	}
}
