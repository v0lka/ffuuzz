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

func TestNativeAuthorityHistoryPreservesInitialInputEqualToKnownPacket(t *testing.T) {
	for _, guidance := range []string{`[]`, `[{"id":"guidance-1","text":"Retain the entire delivered instruction"}]`} {
		t.Run(guidance, func(t *testing.T) {
			old := `{"goal_version":1,"plan_version":1,"user_messages":` + guidance + `,"new_step_ids":["old-choice"]}`
			const latest = `{"goal_version":1,"plan_version":2,"user_messages":[],"new_step_ids":["current-choice"]}`
			req := requestFixture()
			req.Input = old
			calls, boundaries, acknowledgements := 0, 0, 0
			req.Boundary = func(context.Context) (string, func() error, error) {
				boundaries++
				packet := latest
				if boundaries == 1 {
					packet = old
				}
				return packet, func() error { acknowledgements++; return nil }, nil
			}
			req.Tools = []tools.Tool{readTool("get_task_context", func(context.Context, json.RawMessage) (tools.ToolResult, error) {
				return tools.ToolResult{Content: `{"state":"running"}`}, nil
			})}
			req.Caller = callerFunc(func(_ context.Context, request spark.ChatRequest) (*spark.ChatResponse, error) {
				calls++
				firstUser, originals, current := "", 0, 0
				for _, message := range request.Messages {
					if message.Role != "user" {
						continue
					}
					if firstUser == "" {
						firstUser = message.Content
					}
					if message.Content == old {
						originals++
					}
					if message.Content == latest {
						current++
					}
				}
				if firstUser != req.Input || calls > 1 && (originals != 1 || current != 1) {
					return nil, errors.New("history projection changed the immutable input or kept duplicate old authority")
				}
				if calls < 3 {
					return response("get_task_context", `{"page":0}`), nil
				}
				return finishResponse("The immutable initial input is retained."), nil
			})
			result, err := RunInteraction(context.Background(), req)
			if err != nil || result.Outcome != OutcomeFinished || calls != 3 || boundaries != 3 || acknowledgements != 3 {
				t.Fatal("initial packet lookalike changed native history or ACK/finish semantics", result.Outcome, err, calls, boundaries, acknowledgements)
			}
		})
	}
}

func TestNativeIdempotentDelegationObservationDoesNotResetRejectedPlans(t *testing.T) {
	for _, code := range []string{"NO_PLAN_PROGRESS", "IDENTITY_CONFLICT"} {
		t.Run(code, func(t *testing.T) {
			req := requestFixture()
			calls, proposals, observations, boundaries, acknowledgements := 0, 0, 0, 0, 0
			const authority = `{"goal_version":1,"plan_version":1,"user_messages":[],"execution_context":{"current_plan_version":1,"candidate_steps":[],"owned_work_pending":false,"failed_steps":[]}}`
			req.Boundary = func(context.Context) (string, func() error, error) {
				boundaries++
				return authority, func() error { acknowledgements++; return nil }, nil
			}
			delegate := readTool("delegate_role", func(context.Context, json.RawMessage) (tools.ToolResult, error) {
				observations++
				// Observe an already retained completed delegation. No new child
				// is accepted and the trusted execution context stays unchanged.
				return tools.ToolResult{Content: `{"delegation_id":"retained-child","status":"completed","result_ref":"retained-child","cleanup_pending":false}`}, nil
			})
			delegate.ToolGroup = tools.GroupRemoteWrite
			req.Tools = []tools.Tool{
				readTool("propose_plan", func(context.Context, json.RawMessage) (tools.ToolResult, error) {
					proposals++
					raw, _ := json.Marshal(contract.RoleFailure{Code: code, Message: "Rejected unchanged proposal"})
					return tools.ToolResult{Content: string(raw), IsError: true}, nil
				}), delegate,
			}
			req.Caller = callerFunc(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
				calls++
				if calls == 3 {
					return response("delegate_role", `{"page":0}`), nil
				}
				if calls > 4 {
					return finishResponse("A repeated observation must not grant another correction budget."), nil
				}
				return response("propose_plan", `{"page":0}`), nil
			})
			result, err := RunInteraction(context.Background(), req)
			if !errors.Is(err, contract.ErrNoProgress) || result != (RunResult{}) || calls != 4 || proposals != 3 || observations != 1 || boundaries != 4 || acknowledgements != 4 {
				t.Fatal("an idempotent read reset rejection progress or fabricated completion", result.Outcome, err, calls, proposals, observations, boundaries, acknowledgements)
			}
		})
	}
}
