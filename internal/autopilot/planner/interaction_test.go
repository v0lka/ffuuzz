package planner

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	spark "github.com/v0lka/sp4rk/llm"
	"github.com/v0lka/sp4rk/tools"
)

func TestNativeInteractionPreparedPlanStopsWithoutAnotherModelCall(t *testing.T) {
	for _, limit := range []int{12, 4, 1} {
		t.Run(strconv.Itoa(limit), func(t *testing.T) {
			req := requestFixture()
			req.MaxSteps = limit
			committed, modelCalls, toolCalls, checks := false, 0, 0, 0
			req.PlanPrepared = func(context.Context) (bool, error) {
				checks++
				return committed, nil
			}
			req.Tools = []tools.Tool{readTool("propose_plan", func(context.Context, json.RawMessage) (tools.ToolResult, error) {
				toolCalls++
				committed = true
				return tools.ToolResult{Content: `{"plan_version":1,"requires_user_start":true}`}, nil
			})}
			req.Caller = callerFunc(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
				modelCalls++
				return response("propose_plan", `{"page":0}`), nil
			})
			result, err := RunInteraction(context.Background(), req)
			if err != nil || result.Outcome != OutcomePlanPrepared || result.Answer != "Plan prepared. Waiting for your Start." || modelCalls != 1 || toolCalls != 1 || checks < 2 {
				t.Fatal("durable plan required another model call or synthetic finish", result, err, modelCalls, toolCalls, checks)
			}
		})
	}
}

func TestNativeInteractionPreparedRequiresSuccessfulLastPlanTool(t *testing.T) {
	for _, scenario := range []string{"early_pause", "other_tool", "failed_plan_tool", "later_other_tool"} {
		t.Run(scenario, func(t *testing.T) {
			req := requestFixture()
			prepared, calls := scenario == "early_pause", 0
			req.PlanPrepared = func(context.Context) (bool, error) { return prepared, nil }
			req.Tools = []tools.Tool{
				readTool("propose_plan", func(context.Context, json.RawMessage) (tools.ToolResult, error) {
					prepared = scenario != "later_other_tool"
					return tools.ToolResult{Content: `{"plan_version":1}`, IsError: scenario == "failed_plan_tool"}, nil
				}),
				readTool("inspect_inputs", func(context.Context, json.RawMessage) (tools.ToolResult, error) {
					prepared = true
					return tools.ToolResult{Content: `{"selected_inputs":1}`}, nil
				}),
			}
			req.Caller = callerFunc(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
				calls++
				name := "propose_plan"
				if scenario == "other_tool" || scenario == "later_other_tool" && calls > 1 {
					name = "inspect_inputs"
				}
				return response(name, `{"page":0}`), nil
			})
			result, err := RunInteraction(context.Background(), req)
			expectedCalls := 1
			switch scenario {
			case "early_pause":
				expectedCalls = 0
			case "later_other_tool":
				expectedCalls = 2
			}
			if err == nil || result != (RunResult{}) || calls != expectedCalls {
				t.Fatal("arbitrary pause/result became prepared plan", result, err, calls)
			}
		})
	}
}

func TestNativeInteractionPreparedCallbackErrorsRemainFailures(t *testing.T) {
	cause := errors.New("durable plan postcondition could not be confirmed")
	for _, scenario := range []string{"initial", "after_plan", "final_iteration", "after_finish"} {
		t.Run(scenario, func(t *testing.T) {
			req := requestFixture()
			committed, checks, calls := false, 0, 0
			if scenario == "final_iteration" {
				req.MaxSteps = 1
			}
			req.PlanPrepared = func(context.Context) (bool, error) {
				checks++
				if scenario == "initial" || committed || scenario == "after_finish" && checks > 1 {
					return false, cause
				}
				return false, nil
			}
			req.Tools = []tools.Tool{readTool("propose_plan", func(context.Context, json.RawMessage) (tools.ToolResult, error) {
				committed = true
				return tools.ToolResult{Content: `{"plan_version":1}`}, nil
			})}
			req.Caller = callerFunc(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
				calls++
				if scenario == "after_finish" {
					return finishResponse("Explicit interaction finish"), nil
				}
				return response("propose_plan", `{"page":0}`), nil
			})
			result, err := RunInteraction(context.Background(), req)
			expectedCalls := 1
			if scenario == "initial" {
				expectedCalls = 0
			}
			if !errors.Is(err, cause) || result != (RunResult{}) || calls != expectedCalls {
				t.Fatal("callback failure was ignored or retried inference", result, err, calls)
			}
		})
	}
}

func TestNativeInteractionPreparedDoesNotMaskCancellationOrDeadline(t *testing.T) {
	for _, scenario := range []string{"already_cancelled", "already_expired", "cancel_in_pause_callback", "cancel_on_last_plan"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			expected := context.Canceled
			switch scenario {
			case "already_expired":
				var stop context.CancelFunc
				ctx, stop = context.WithDeadline(ctx, time.Now().Add(-time.Second))
				defer stop()
				expected = context.DeadlineExceeded
			case "already_cancelled":
				cancel()
			}
			req := requestFixture()
			committed, calls := false, 0
			if scenario == "cancel_on_last_plan" {
				req.MaxSteps = 1
			}
			req.PlanPrepared = func(context.Context) (bool, error) {
				if committed && scenario == "cancel_in_pause_callback" {
					cancel()
				}
				return committed, nil
			}
			req.Tools = []tools.Tool{readTool("propose_plan", func(context.Context, json.RawMessage) (tools.ToolResult, error) {
				committed = true
				if scenario == "cancel_on_last_plan" {
					cancel()
				}
				return tools.ToolResult{Content: `{"plan_version":1}`}, nil
			})}
			req.Caller = callerFunc(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
				calls++
				return response("propose_plan", `{"page":0}`), nil
			})
			result, err := RunInteraction(ctx, req)
			expectedCalls := 1
			if scenario == "already_cancelled" || scenario == "already_expired" {
				expectedCalls = 0
			}
			if !errors.Is(err, expected) || result != (RunResult{}) || calls != expectedCalls {
				t.Fatal("cancellation/deadline became successful prepared plan", result, err, calls)
			}
		})
	}
}

func TestNativeInteractionPreparedDoesNotMaskAnotherSDKFailure(t *testing.T) {
	req := requestFixture()
	prepared, calls := false, 0
	cause := errors.New("model transport failed after earlier plan")
	req.PlanPrepared = func(context.Context) (bool, error) { return prepared, nil }
	req.Tools = []tools.Tool{readTool("propose_plan", func(context.Context, json.RawMessage) (tools.ToolResult, error) {
		return tools.ToolResult{Content: `{"plan_version":1}`}, nil
	})}
	req.Caller = callerFunc(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
		calls++
		if calls == 1 {
			return response("propose_plan", `{"page":0}`), nil
		}
		prepared = true
		return nil, cause
	})
	result, err := RunInteraction(context.Background(), req)
	if !errors.Is(err, cause) || result != (RunResult{}) || calls != 2 {
		t.Fatal("an unrelated SDK failure became successful prepared plan", result, err, calls)
	}
}

func TestNativeInteractionStrictFinishAndCompatibilityRemainUnchanged(t *testing.T) {
	for _, callback := range []bool{false, true} {
		req := requestFixture()
		if callback {
			req.PlanPrepared = func(context.Context) (bool, error) { return false, nil }
		}
		req.Caller = callerFunc(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
			return finishResponse("Only this interaction finished"), nil
		})
		result, err := RunInteraction(context.Background(), req)
		if err != nil || result.Outcome != OutcomeFinished || result.Answer != "Only this interaction finished" {
			t.Fatal("strict native finish changed", result, err)
		}
		answer, err := Run(context.Background(), req)
		if err != nil || answer != result.Answer {
			t.Fatal("answer-only compatibility wrapper changed", answer, err)
		}
		req.Caller = callerFunc(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
			return &spark.ChatResponse{Model: "planner-model", StopReason: "end_turn", Message: spark.Message{Role: "assistant", Content: "The plan is ready"}}, nil
		})
		if result, err := RunInteraction(context.Background(), req); err == nil || result != (RunResult{}) {
			t.Fatal("plain text became a successful host/finish outcome", result, err)
		}
	}
	req := requestFixture()
	req.PlanPrepared = func(context.Context) (bool, error) { panic("private callback panic") }
	req.Caller = callerFunc(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
		t.Fatal("panicking callback dispatched inference")
		return nil, nil
	})
	if result, err := RunInteraction(context.Background(), req); !errors.Is(err, contract.ErrInvalid) || result != (RunResult{}) {
		t.Fatal("callback panic crossed runner boundary", result, err)
	}
}
