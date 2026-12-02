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

func TestReportingFinishAdvertisedOnlyAfterActualAssignedAction(t *testing.T) {
	req := requestFixture()
	req.Mode = ModeReporting
	settled, calls, actions := false, 0, 0
	req.FinishAllowed = func(context.Context) (bool, error) { return settled, nil }
	req.Tools = []tools.Tool{readTool("delegate_role", func(context.Context, json.RawMessage) (tools.ToolResult, error) {
		actions++
		settled = true
		return tools.ToolResult{Content: `{"status":"completed"}`}, nil
	})}
	req.Caller = callerFunc(func(_ context.Context, request spark.ChatRequest) (*spark.ChatResponse, error) {
		calls++
		hasFinish, hasDelegate := false, false
		for _, tool := range request.Tools {
			hasFinish = hasFinish || tool.Name == "finish"
			hasDelegate = hasDelegate || tool.Name == "delegate_role"
		}
		if hasFinish != settled || hasDelegate == settled {
			t.Fatal("reporting catalogue did not follow the host postcondition", hasFinish, hasDelegate, settled)
		}
		if calls == 1 {
			return response("delegate_role", `{"page":0}`), nil
		}
		return finishResponse("The assigned Reporter interaction has settled"), nil
	})
	result, err := RunInteraction(context.Background(), req)
	if err != nil || result.Outcome != OutcomeFinished || calls != 2 || actions != 1 {
		t.Fatal(result, err, calls, actions)
	}
}

func TestReportingSettledDelegationRejectedBeforeAckAndAuthorization(t *testing.T) {
	for _, alreadySettled := range []bool{false, true} {
		t.Run(map[bool]string{false: "after_native_delegation", true: "already_settled"}[alreadySettled], func(t *testing.T) {
			req := requestFixture()
			req.Mode = ModeReporting
			settled, calls, actions, acknowledged, authorized := alreadySettled, 0, 0, 0, 0
			req.FinishAllowed = func(context.Context) (bool, error) { return settled, nil }
			req.Tools = []tools.Tool{readTool("delegate_role", func(context.Context, json.RawMessage) (tools.ToolResult, error) {
				actions++
				settled = true
				return tools.ToolResult{Content: `{"status":"completed"}`}, nil
			})}
			req.Authorize = func(context.Context, string) error { authorized++; return nil }
			req.Boundary = func(context.Context) (string, func() error, error) {
				return "Trusted current guidance", func() error { acknowledged++; return nil }, nil
			}
			req.Caller = callerFunc(func(_ context.Context, request spark.ChatRequest) (*spark.ChatResponse, error) {
				calls++
				for _, tool := range request.Tools {
					if settled && tool.Name == "delegate_role" {
						t.Fatal("settled reporting target remained advertised")
					}
				}
				// An uncooperative caller must not bypass the exact provider catalog.
				return response("delegate_role", `{"page":0}`), nil
			})
			result, err := RunInteraction(context.Background(), req)
			wantEffects := 1
			if alreadySettled {
				wantEffects = 0
			}
			if !errors.Is(err, contract.ErrInvalid) || result != (RunResult{}) || calls != wantEffects+1 || actions != wantEffects || acknowledged != wantEffects || authorized != wantEffects {
				t.Fatal("unadvertised delegation reached acknowledgment or execution", result, err, calls, actions, acknowledged, authorized)
			}
		})
	}
}

func TestReportingCatalogRetainsOtherNativeActionsAfterSettlement(t *testing.T) {
	req := requestFixture()
	req.Mode = ModeReporting
	req.FinishAllowed = func(context.Context) (bool, error) { return true, nil }
	for _, name := range []string{"delegate_role", "get_task_context", "ask_user", "propose_plan", "request_task_stop"} {
		req.Tools = append(req.Tools, readTool(name, func(context.Context, json.RawMessage) (tools.ToolResult, error) {
			t.Fatal("catalog inspection dispatched an unchosen action")
			return tools.ToolResult{}, nil
		}))
	}
	req.Caller = callerFunc(func(_ context.Context, request spark.ChatRequest) (*spark.ChatResponse, error) {
		advertised := map[string]bool{}
		for _, definition := range request.Tools {
			advertised[definition.Name] = true
		}
		for _, name := range []string{"get_task_context", "ask_user", "propose_plan", "request_task_stop", "finish"} {
			if !advertised[name] {
				t.Fatal("settled reporting removed another native action", name)
			}
		}
		if advertised["delegate_role"] || len(advertised) != 5 {
			t.Fatal("settled reporting catalog retained delegation or changed its shape")
		}
		return finishResponse("The assigned Reporter interaction has settled"), nil
	})
	result, err := RunInteraction(context.Background(), req)
	if err != nil || result.Outcome != OutcomeFinished || len(req.Tools) != 5 || req.Tools[0].Name() != "delegate_role" {
		t.Fatal("reporting filter mutated its caller-owned registry", result, err)
	}
}

func TestReportingCannotFinishBeforeAssignedActionOrAfterPostconditionRevocation(t *testing.T) {
	for _, scenario := range []string{"early_finish", "postcondition_revoked", "observation_error"} {
		t.Run(scenario, func(t *testing.T) {
			req := requestFixture()
			req.Mode = ModeReporting
			checks, calls, actions := 0, 0, 0
			req.FinishAllowed = func(context.Context) (bool, error) {
				checks++
				if scenario == "observation_error" {
					return false, contract.ErrStopped
				}
				return scenario == "postcondition_revoked" && checks == 1, nil
			}
			req.Tools = []tools.Tool{readTool("delegate_role", func(context.Context, json.RawMessage) (tools.ToolResult, error) {
				actions++
				return tools.ToolResult{}, nil
			})}
			req.Caller = callerFunc(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
				calls++
				return finishResponse("An unsupported early finish"), nil
			})
			result, err := RunInteraction(context.Background(), req)
			want := contract.ErrReportingPending
			if scenario == "observation_error" {
				want = contract.ErrStopped
			}
			if !errors.Is(err, want) || result != (RunResult{}) || actions != 0 || scenario == "observation_error" && calls != 0 {
				t.Fatal("unfulfilled reporting purpose was accepted", result, err, calls, actions)
			}
		})
	}
}
