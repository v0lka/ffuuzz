package planner

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"ffuuzz/internal/autopilot/contract"
	spark "github.com/v0lka/sp4rk/llm"
	"github.com/v0lka/sp4rk/tools"
)

func TestNativeRepeatedRejectedPlansStopWithoutSyntheticFinish(t *testing.T) {
	for _, code := range []string{"NO_PLAN_PROGRESS", "IDENTITY_CONFLICT", "INVALID_ROLE_RESULT", "PLAN_SOURCE_ROLE_INVALID", "PERMISSION_DENIED", "OPERATION_FAILED", "INPUTS_UNAVAILABLE"} {
		t.Run(code, func(t *testing.T) {
			req := requestFixture()
			calls, proposals, reads := 0, 0, 0
			req.Tools = []tools.Tool{
				readTool("propose_plan", func(context.Context, json.RawMessage) (tools.ToolResult, error) {
					proposals++
					raw, _ := json.Marshal(contract.RoleFailure{Code: code, Message: "PRIVATE_TOOL_TEXT"})
					return tools.ToolResult{Content: string(raw), IsError: true}, nil
				}),
				readTool("get_task_context", func(context.Context, json.RawMessage) (tools.ToolResult, error) {
					reads++
					return tools.ToolResult{Content: `{"plan_version":1}`}, nil
				}),
			}
			req.Caller = callerFunc(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
				calls++
				if calls == 2 {
					return response("get_task_context", `{"page":0}`), nil
				}
				if calls > 4 {
					t.Fatal("repeated rejected proposals dispatched another inference")
				}
				return response("propose_plan", `{"page":0}`), nil
			})
			result, err := RunInteraction(context.Background(), req)
			if !errors.Is(err, contract.ErrNoProgress) || result.Outcome != "" || result.Answer != "" || calls != 4 || proposals != 3 || reads != 1 {
				t.Fatal("no-progress loop continued or fabricated completion", result, err, calls, proposals, reads)
			}
		})
	}
}

func TestNoPlanProgressUsesSharedFixedSafeFeedback(t *testing.T) {
	raw, _ := json.Marshal(contract.RoleFailure{Code: "NO_PLAN_PROGRESS", Message: "PRIVATE_UNTRUSTED_TOOL_PROSE"})
	var failure contract.RoleFailure
	if json.Unmarshal([]byte(failureContent(string(raw))), &failure) != nil || failure.Code != "NO_PLAN_PROGRESS" || failure.Message != NoPlanProgressMessage || failure.Retryable {
		t.Fatal("safe feedback did not use the fixed shared recovery message")
	}
}

func TestNativeRejectedProposalStillAllowsUsefulPlanAndExplicitFinish(t *testing.T) {
	req := requestFixture()
	calls, proposals := 0, 0
	version := 1
	req.Boundary = func(context.Context) (string, func() error, error) {
		raw, _ := json.Marshal(map[string]int{"goal_version": 1, "plan_version": version})
		return string(raw), func() error { return nil }, nil
	}
	req.Tools = []tools.Tool{readTool("propose_plan", func(context.Context, json.RawMessage) (tools.ToolResult, error) {
		proposals++
		if proposals == 3 {
			version = 2
			return tools.ToolResult{Content: `{"plan_version":2}`}, nil
		}
		return tools.ToolResult{Content: `{"code":"NO_PLAN_PROGRESS","message":"rejected","retryable":false}`, IsError: true}, nil
	})}
	req.Caller = callerFunc(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
		calls++
		if calls == 6 {
			return finishResponse("Changed work was accepted; remaining work is pending."), nil
		}
		return response("propose_plan", `{"page":0}`), nil
	})
	result, err := RunInteraction(context.Background(), req)
	if err != nil || result.Outcome != OutcomeFinished || calls != 6 || proposals != 5 {
		t.Fatal("successful changed plan did not reset no-progress observation", result, err, calls, proposals)
	}
}
