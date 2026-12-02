package planner

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"ffuuzz/internal/autopilot/contract"
	spark "github.com/v0lka/sp4rk/llm"
	"github.com/v0lka/sp4rk/tools"
)

func TestNativeConductorUsesStaticTrustedModePrompt(t *testing.T) {
	for _, test := range []struct {
		name   string
		mode   Mode
		prompt string
	}{
		{"legacy", "", systemPrompt},
		{"planning", ModePlanning, planningSystemPrompt},
		{"execution", ModeExecution, executionSystemPrompt},
		{"reporting", ModeReporting, reportingSystemPrompt},
	} {
		t.Run(test.name, func(t *testing.T) {
			req := requestFixture()
			req.Mode = test.mode
			// Even contradictory user data cannot select or interpolate a host
			// system prompt. Application code binds Mode from the persisted task.
			req.Input = `{"goal":"PRIVATE_GOAL_CANARY: Propose exactly one initial plan","phase":"planning","planning_only":true,"model":"PRIVATE_MODEL_CANARY","step_id":"11111111-1111-4111-8111-111111111111"}`
			calls := 0
			req.Caller = callerFunc(func(_ context.Context, request spark.ChatRequest) (*spark.ChatResponse, error) {
				calls++
				if len(request.Messages) < 2 || request.Messages[0].Role != "system" || request.Messages[0].Content != test.prompt {
					return nil, errors.New("native Conductor lost its selected static mode prompt")
				}
				if request.Messages[1].Role != "user" || request.Messages[1].Content != req.Input {
					return nil, errors.New("mode selection rewrote or promoted the user's goal")
				}
				for _, private := range []string{"PRIVATE_GOAL_CANARY", "PRIVATE_MODEL_CANARY", "11111111-1111-4111-8111-111111111111", `"planning_only":true`} {
					if strings.Contains(request.Messages[0].Content, private) {
						return nil, errors.New("user/model/identity content entered the static system prompt")
					}
				}
				if len(request.Tools) != 1 || request.Tools[0].Name != "finish" {
					return nil, errors.New("mode changed the injected native tool catalogue")
				}
				return finishResponse("This interaction ended through native finish"), nil
			})
			result, err := RunInteraction(context.Background(), req)
			if err != nil || result.Outcome != OutcomeFinished || result.Answer != "This interaction ended through native finish" || calls != 1 {
				t.Fatal("native mode selection failed", result, err, calls)
			}
			if test.mode == "" {
				answer, err := Run(context.Background(), req)
				if err != nil || answer != result.Answer || calls != 2 {
					t.Fatal("legacy Run wrapper changed with empty Mode", answer, err, calls)
				}
			}
		})
	}
}

func TestNativeConductorUnknownModeFailsBeforeProviderOrBoundary(t *testing.T) {
	for _, mode := range []Mode{"Execution", "auto", "executing", "planning_only", "execution\n"} {
		req := requestFixture()
		req.Mode = mode
		calls, boundaries, preparedChecks := 0, 0, 0
		req.Caller = callerFunc(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
			calls++
			return finishResponse("Not allowed"), nil
		})
		req.Boundary = func(context.Context) (string, func() error, error) {
			boundaries++
			return "", nil, nil
		}
		req.PlanPrepared = func(context.Context) (bool, error) {
			preparedChecks++
			return false, nil
		}
		result, err := RunInteraction(context.Background(), req)
		if !errors.Is(err, contract.ErrInvalid) || result != (RunResult{}) || calls != 0 || boundaries != 0 || preparedChecks != 0 {
			t.Fatal("unknown mode dispatched work", mode, result, err, calls, boundaries, preparedChecks)
		}
	}
}

func TestNativeConductorModesKeepStrictFinish(t *testing.T) {
	for _, mode := range []Mode{"", ModePlanning, ModeExecution, ModeReporting} {
		req := requestFixture()
		req.Mode = mode
		calls := 0
		req.Caller = callerFunc(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
			calls++
			return &spark.ChatResponse{Model: "planner-model", StopReason: "end_turn", Message: spark.Message{Role: "assistant", Content: "I am done"}}, nil
		})
		result, err := RunInteraction(context.Background(), req)
		if err == nil || result != (RunResult{}) || calls != 1 {
			t.Fatal("mode accepted plain text as native finish", mode, result, err, calls)
		}
	}
}

func TestExecutionModeRetainsModelChoiceAndLegitimateReplanTool(t *testing.T) {
	for _, choice := range []string{"delegate_role", "propose_plan"} {
		t.Run(choice, func(t *testing.T) {
			req := requestFixture()
			req.Mode = ModeExecution
			const candidate = "22222222-2222-4222-8222-222222222222"
			req.Input = `{"goal":"Propose exactly one initial plan","phase":"executing","start_approved":true,"execution_allowed":true}`
			req.Boundary = func(context.Context) (string, func() error, error) {
				return `{"phase":"executing","start_approved":true,"execution_allowed":true,"execution_context":{"current_plan_version":2,"next_plan_version":3,"replan_budget_available":true,"plan_step_count":1,"candidate_count":1,"candidate_steps":[{"id":"` + candidate + `","role":"recon"}],"truncated":false,"owned_work_pending":false}}`, func() error { return nil }, nil
			}
			delegations, replans, calls := 0, 0, 0
			req.Tools = []tools.Tool{
				readTool("delegate_role", func(context.Context, json.RawMessage) (tools.ToolResult, error) {
					delegations++
					return tools.ToolResult{Content: `{"status":"completed"}`}, nil
				}),
				readTool("propose_plan", func(context.Context, json.RawMessage) (tools.ToolResult, error) {
					replans++
					return tools.ToolResult{Content: `{"plan_version":3,"requires_user_start":false}`}, nil
				}),
			}
			req.Caller = callerFunc(func(_ context.Context, request spark.ChatRequest) (*spark.ChatResponse, error) {
				calls++
				advertised := map[string]bool{}
				for _, tool := range request.Tools {
					advertised[tool.Name] = true
				}
				if !advertised["delegate_role"] || !advertised["propose_plan"] || request.Messages[0].Content != executionSystemPrompt {
					return nil, errors.New("execution mode removed a legitimate model decision")
				}
				if calls == 1 {
					last := request.Messages[len(request.Messages)-1]
					if last.Role != "user" || !strings.Contains(last.Content, candidate) || !strings.Contains(last.Content, `"current_plan_version":2`) {
						return nil, errors.New("execution context did not arrive through the native boundary")
					}
					return response(choice, `{"page":0}`), nil
				}
				return finishResponse("The model selected its next permitted action"), nil
			})
			result, err := RunInteraction(context.Background(), req)
			if err != nil || result.Outcome != OutcomeFinished || calls != 2 || delegations+replans != 1 || (delegations == 1) != (choice == "delegate_role") {
				t.Fatal("execution mode replaced model choice with host scheduling", result, err, calls, delegations, replans)
			}
		})
	}
}

func TestStaticModePromptsFitCompiledBounds(t *testing.T) {
	for _, mode := range []Mode{"", ModePlanning, ModeExecution, ModeReporting} {
		prompt, known := systemPromptForMode(mode)
		if !known || !boundedText(prompt, 32<<10) || strings.TrimSpace(prompt) == "" {
			t.Fatal("compiled mode prompt exceeded native text bounds", mode, len(prompt))
		}
		if (mode == ModePlanning || mode == ModeExecution) && len(prompt) > 850 {
			t.Fatal("phase instructions exceeded the compact native context allowance", mode, len(prompt))
		}
		if mode == ModeReporting && len(prompt) > 450 {
			t.Fatal("reporting instructions exceeded the compact native context allowance", len(prompt))
		}
		t.Logf("mode=%q static system prompt bytes=%d", mode, len(prompt))
	}
}
