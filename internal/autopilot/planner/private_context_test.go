package planner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"ffuuzz/internal/autopilot/contract"
	spark "github.com/v0lka/sp4rk/llm"
	"github.com/v0lka/sp4rk/tools"
)

type privateContextCaller struct {
	callerFunc
	clears     atomic.Int32
	clearPanic bool
}

func (c *privateContextCaller) ClearPrivateContext() {
	c.clears.Add(1)
	if c.clearPanic {
		panic("PRIVATE_CONTEXT_CLEAR_PANIC")
	}
}

func TestPlannerClearsPrivateContextOnEveryExit(t *testing.T) {
	for _, scenario := range []string{"finished", "provider_error", "invalid_result", "call_limit", "cancelled_call", "already_cancelled", "invalid_request", "nil_context", "boundary_error", "caller_panic", "clear_panic"} {
		t.Run(scenario, func(t *testing.T) {
			req := requestFixture()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			calls, effects := 0, 0
			caller := &privateContextCaller{clearPanic: scenario == "clear_panic"}
			caller.callerFunc = func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
				calls++
				if caller.clears.Load() != 0 {
					t.Error("private state was cleared before native execution drained")
				}
				switch scenario {
				case "provider_error":
					return nil, errors.New("PRIVATE_PROVIDER_ERROR")
				case "invalid_result":
					return response("finish", `{}`), nil
				case "call_limit":
					return response("inspect_inputs", fmt.Sprintf(`{"page":%d}`, calls)), nil
				case "cancelled_call":
					cancel()
					return nil, context.Canceled
				case "caller_panic":
					panic("PRIVATE_CALLER_PANIC")
				}
				return finishResponse("This interaction is finished."), nil
			}
			req.Caller = caller
			switch scenario {
			case "call_limit":
				req.MaxSteps = 2
				req.Tools = []tools.Tool{readTool("inspect_inputs", func(context.Context, json.RawMessage) (tools.ToolResult, error) {
					effects++
					return tools.ToolResult{Content: "A bounded factual observation without a finish."}, nil
				})}
			case "already_cancelled":
				cancel()
			case "invalid_request":
				req.Input = ""
			case "boundary_error":
				req.Boundary = func(context.Context) (string, func() error, error) {
					return "", nil, contract.ErrInterrupted
				}
			}
			runCtx := ctx
			if scenario == "nil_context" {
				runCtx = nil
			}
			answer, err := Run(runCtx, req)
			if caller.clears.Load() != 1 {
				t.Fatal("native Planner caller was not cleared exactly once", caller.clears.Load())
			}
			if scenario == "finished" {
				if err != nil || answer == "" || calls != 1 {
					t.Fatal("cleanup changed valid native completion", answer, err, calls)
				}
				return
			}
			if err == nil || answer != "" || strings.Contains(err.Error(), "PRIVATE_") {
				t.Fatal("failed execution leaked private text or published an answer", answer, err)
			}
			if scenario == "already_cancelled" || scenario == "invalid_request" || scenario == "nil_context" || scenario == "boundary_error" {
				if calls != 0 {
					t.Fatal("invalid/cancelled boundary reached model", calls)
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
				t.Fatal("cleanup panic escaped the Planner guard", err)
			}
		})
	}
}

func TestPlannerClearsPrivateContextAfterPreparedPlanWithoutFinish(t *testing.T) {
	for _, limit := range []int{12, 1} {
		t.Run(strconv.Itoa(limit), func(t *testing.T) {
			req := requestFixture()
			req.MaxSteps = limit
			prepared, calls, effects := false, 0, 0
			caller := &privateContextCaller{callerFunc: func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
				calls++
				return response("propose_plan", `{"page":0}`), nil
			}}
			req.Caller = caller
			req.PlanPrepared = func(context.Context) (bool, error) { return prepared, nil }
			req.Tools = []tools.Tool{readTool("propose_plan", func(context.Context, json.RawMessage) (tools.ToolResult, error) {
				if caller.clears.Load() != 0 {
					t.Error("private context cleared before the durable proposal")
				}
				effects++
				prepared = true
				return tools.ToolResult{Content: `{"plan_version":1,"requires_user_start":true}`}, nil
			})}
			result, err := RunInteraction(context.Background(), req)
			if err != nil || result.Outcome != OutcomePlanPrepared || calls != 1 || effects != 1 || caller.clears.Load() != 1 {
				t.Fatal("host plan handoff did not clear private context without another model call", result, err, calls, effects, caller.clears.Load())
			}
		})
	}
}
