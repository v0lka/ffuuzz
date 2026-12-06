package planner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	spark "github.com/v0lka/sp4rk/llm"
	"github.com/v0lka/sp4rk/tools"
)

type callerFunc func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error)

func (f callerFunc) Call(ctx context.Context, request spark.ChatRequest) (*spark.ChatResponse, error) {
	return f(ctx, request)
}

type fixtureTool struct {
	tools.BaseTool
	run func(context.Context, json.RawMessage) (tools.ToolResult, error)
}

func (t *fixtureTool) Execute(ctx context.Context, input json.RawMessage) (tools.ToolResult, error) {
	return t.run(ctx, input)
}

func requestFixture() RunRequest {
	return RunRequest{ModelIdentity: "openai/planner-model", ContextTokens: 32768, OutputTokens: 2048,
		MaxSteps: 12, Input: `{"task":"selected inputs only","state":"planning"}`,
		Authorize: func(context.Context, string) error { return nil },
		Boundary:  func(context.Context) (string, func() error, error) { return "", nil, nil }}
}

func readTool(name string, fn func(context.Context, json.RawMessage) (tools.ToolResult, error)) *fixtureTool {
	return &fixtureTool{BaseTool: tools.BaseTool{ToolName: name, ToolDescription: "Read only the selected task data.",
		ToolGroup: tools.GroupRemoteRead, Policy: tools.PolicyAlwaysAllow,
		Schema: json.RawMessage(`{"type":"object","properties":{"page":{"type":"integer","minimum":0}},"required":["page"],"additionalProperties":false}`)}, run: fn}
}

func response(name, input string) *spark.ChatResponse {
	return &spark.ChatResponse{Model: "planner-model", StopReason: "tool_use", Message: spark.Message{Role: "assistant",
		ToolCalls: []spark.ToolCall{{ID: "call", Name: name, Input: json.RawMessage(input)}}}}
}

func finishResponse(answer string) *spark.ChatResponse {
	input, _ := json.Marshal(map[string]string{"answer": answer})
	return response("finish", string(input))
}

func TestNativeConductorChoosesToolsAndFinishesOnlyInteraction(t *testing.T) {
	req := requestFixture()
	var sequence []string
	for _, name := range []string{"get_task_context", "propose_plan", "delegate_role", "get_step_result"} {
		req.Tools = append(req.Tools, readTool(name, func(context.Context, json.RawMessage) (tools.ToolResult, error) {
			sequence = append(sequence, name)
			return tools.ToolResult{Content: `{"status":"committed","task_state":"running"}`}, nil
		}))
	}
	calls := 0
	chosen := []string{"get_task_context", "propose_plan", "delegate_role", "get_step_result"}
	req.Caller = callerFunc(func(_ context.Context, call spark.ChatRequest) (*spark.ChatResponse, error) {
		if call.MaxTokens != req.OutputTokens || len(call.Tools) != len(req.Tools)+1 || call.CallPurpose != spark.CallPurposeExecutor {
			t.Fatalf("unexpected native call: %#v", call)
		}
		if !strings.Contains(call.Messages[0].Content, "does not complete the task") {
			t.Fatal("prompt lost task/interaction distinction")
		}
		calls++
		if calls <= len(chosen) {
			return response(chosen[calls-1], `{"page":0}`), nil
		}
		return finishResponse("Recon is committed; the remaining goal still needs Fuzzer and Reporter."), nil
	})
	answer, err := Run(context.Background(), req)
	if err != nil || !strings.Contains(answer, "remaining goal") || strings.Join(sequence, ",") != strings.Join(chosen, ",") || calls != 5 {
		t.Fatalf("answer=%q err=%v tools=%v calls=%d", answer, err, sequence, calls)
	}
}

func TestBoundaryMessagesAreAcknowledgedBeforeEffectsAndRetainedInHistory(t *testing.T) {
	req := requestFixture()
	boundaries, calls, acks, effects := 0, 0, 0, 0
	req.Boundary = func(context.Context) (string, func() error, error) {
		boundaries++
		if boundaries == 1 {
			return "Keep the original required objective.", func() error { acks++; return nil }, nil
		}
		return "", nil, nil
	}
	req.Tools = []tools.Tool{readTool("get_task_context", func(context.Context, json.RawMessage) (tools.ToolResult, error) {
		if acks != 1 {
			t.Fatal("tool executed before message acknowledgement")
		}
		effects++
		return tools.ToolResult{Content: `{"state":"running"}`}, nil
	})}
	req.Caller = callerFunc(func(_ context.Context, call spark.ChatRequest) (*spark.ChatResponse, error) {
		calls++
		seen := 0
		for _, message := range call.Messages {
			if strings.Contains(message.Content, "Keep the original required objective.") {
				seen++
				if message.Role != "user" {
					t.Fatal("boundary message did not enter user history")
				}
			}
		}
		if seen != 1 {
			t.Fatalf("message lost/duplicated at call %d: %#v", calls, call.Messages)
		}
		if calls == 1 {
			return response("get_task_context", `{"page":0}`), nil
		}
		return finishResponse("Waiting for the next explicit instruction."), nil
	})
	if _, err := Run(context.Background(), req); err != nil || boundaries != 2 || calls != 2 || acks != 1 || effects != 1 {
		t.Fatalf("err=%v boundaries=%d calls=%d acks=%d effects=%d", err, boundaries, calls, acks, effects)
	}
}

func TestBoundaryFailureAndAckFailureNeverDispatchResponseTool(t *testing.T) {
	for _, phase := range []string{"boundary", "ack", "invalid response", "provider"} {
		t.Run(phase, func(t *testing.T) {
			req := requestFixture()
			calls, acks, effects := 0, 0, 0
			cause := errors.New("private sql or provider details")
			req.Boundary = func(context.Context) (string, func() error, error) {
				if phase == "boundary" {
					return "", nil, cause
				}
				return "Bounded user message", func() error {
					acks++
					if phase == "ack" {
						return cause
					}
					return nil
				}, nil
			}
			req.Tools = []tools.Tool{readTool("delegate_role", func(context.Context, json.RawMessage) (tools.ToolResult, error) {
				effects++
				return tools.ToolResult{}, nil
			})}
			req.Caller = callerFunc(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
				calls++
				if phase == "provider" {
					return nil, cause
				}
				if phase == "invalid response" {
					return response("undeclared", `{}`), nil
				}
				return response("delegate_role", `{"page":0}`), nil
			})
			answer, err := Run(context.Background(), req)
			if err == nil || answer != "" || effects != 0 || strings.Contains(err.Error(), "private") {
				t.Fatalf("answer=%q err=%v effects=%d", answer, err, effects)
			}
			if phase != "invalid response" && !errors.Is(err, cause) {
				t.Fatalf("cause identity lost: %v", err)
			}
			if phase == "boundary" && calls != 0 || phase != "boundary" && calls != 1 || phase == "ack" && acks != 1 || phase != "ack" && acks != 0 {
				t.Fatalf("wrong bookkeeping calls=%d acks=%d", calls, acks)
			}
		})
	}
}

// A host boundary message must arrive with its acknowledgement hook: without
// one, the interaction cannot deliver effects under an unacknowledged
// instruction, so it fails before any inference.
func TestBoundaryMessageWithoutAcknowledgementFailsBeforeInference(t *testing.T) {
	req := requestFixture()
	calls, effects := 0, 0
	req.Boundary = func(context.Context) (string, func() error, error) {
		return "User instruction without acknowledgement", nil, nil
	}
	req.Tools = []tools.Tool{readTool("delegate_role", func(context.Context, json.RawMessage) (tools.ToolResult, error) {
		effects++
		t.Error("an unacknowledged boundary message dispatched tool effects")
		return tools.ToolResult{}, nil
	})}
	req.Caller = callerFunc(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
		calls++
		return finishResponse("unreachable"), nil
	})
	answer, err := Run(context.Background(), req)
	if answer != "" || !errors.Is(err, contract.ErrInvalid) || calls != 0 || effects != 0 {
		t.Fatalf("Run() = %q, err = %v; want contract.ErrInvalid before inference (calls=%d effects=%d)", answer, err, calls, effects)
	}
}

func TestAskUserEndsInteractionAtNextBoundaryWithoutAnotherInference(t *testing.T) {
	req := requestFixture()
	waiting, calls := false, 0
	req.Boundary = func(context.Context) (string, func() error, error) {
		if waiting {
			return "", nil, ErrWaitingUser
		}
		return "", nil, nil
	}
	req.Tools = []tools.Tool{readTool("ask_user", func(context.Context, json.RawMessage) (tools.ToolResult, error) {
		waiting = true
		return tools.ToolResult{Content: `{"state":"waiting_user"}`}, nil
	})}
	req.Caller = callerFunc(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
		calls++
		return response("ask_user", `{"page":0}`), nil
	})
	answer, err := Run(context.Background(), req)
	if answer != "" || !errors.Is(err, ErrWaitingUser) || calls != 1 {
		t.Fatalf("answer=%q err=%v calls=%d", answer, err, calls)
	}
}

func TestNativeConductorHasFreshHistoryAndNoAmbientCapabilities(t *testing.T) {
	req := requestFixture()
	type privateKey struct{}
	ctx := tools.WithWorkspacePathNoProbe(context.WithValue(context.Background(), privateKey{}, "secret"), "/private/tmp/ambient")
	var calls atomic.Int64
	req.Caller = callerFunc(func(ctx context.Context, call spark.ChatRequest) (*spark.ChatResponse, error) {
		calls.Add(1)
		if ctx.Value(privateKey{}) != nil || tools.WorkspacePathFrom(ctx) != "" || len(call.Messages) != 2 || len(call.Tools) != 1 {
			return nil, errors.New("ambient or reused state")
		}
		return finishResponse("This interaction is finished."), nil
	})
	results := make(chan error, 2)
	for range 2 {
		go func() { _, err := Run(ctx, req); results <- err }()
	}
	for range 2 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	if calls.Load() != 2 {
		t.Fatal("wrong fresh caller count")
	}
}

func TestStrictNativeResponseBeforeAcknowledgementOrEffects(t *testing.T) {
	for name, bad := range map[string]*spark.ChatResponse{
		"implicit":      {Model: "planner-model", StopReason: "end_turn", Message: spark.Message{Role: "assistant", Content: "all done"}},
		"unknown":       response("bash_exec", `{}`),
		"start":         response("start_task", `{}`),
		"extra input":   response("inspect_inputs", `{"page":0,"secret":"x"}`),
		"duplicate":     response("inspect_inputs", `{"page":0,"page":1}`),
		"invalid input": response("inspect_inputs", `{"page":-1}`),
		"trailing":      response("inspect_inputs", `{"page":0}{}`),
		"extra finish":  response("finish", `{"answer":"ok","done":true}`),
		"empty finish":  finishResponse("   "),
		"large finish":  finishResponse(strings.Repeat("x", 4097)),
		"wrong model":   {Model: "different", StopReason: "tool_use", Message: spark.Message{Role: "assistant", ToolCalls: []spark.ToolCall{{ID: "id", Name: "finish", Input: []byte(`{"answer":"ok"}`)}}}},
	} {
		t.Run(name, func(t *testing.T) {
			req := requestFixture()
			calls, effects, acks := 0, 0, 0
			req.Boundary = func(context.Context) (string, func() error, error) {
				return "User instruction", func() error { acks++; return nil }, nil
			}
			req.Tools = []tools.Tool{readTool("inspect_inputs", func(context.Context, json.RawMessage) (tools.ToolResult, error) {
				effects++
				return tools.ToolResult{}, nil
			})}
			req.Caller = callerFunc(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) { calls++; return bad, nil })
			answer, err := Run(context.Background(), req)
			if answer != "" || !errors.Is(err, contract.ErrInvalid) || calls != 1 || effects != 0 || acks != 0 {
				t.Fatalf("answer=%q err=%v calls=%d effects=%d acks=%d", answer, err, calls, effects, acks)
			}
		})
	}
}

func TestInvalidToolsFailBeforeInference(t *testing.T) {
	for _, kind := range []string{"group", "policy", "schema", "reference", "duplicate", "user authority", "unknown"} {
		t.Run(kind, func(t *testing.T) {
			req := requestFixture()
			tool := readTool("inspect_inputs", nil)
			req.Tools = []tools.Tool{tool}
			switch kind {
			case "group":
				tool.ToolGroup = tools.GroupLocalRead
			case "policy":
				tool.Policy = tools.PolicyUserConfirm
			case "schema":
				tool.Schema = []byte(`{"type":"object","additionalProperties":true}`)
			case "reference":
				tool.Schema = []byte(`{"type":"object","properties":{"id":{"$ref":"https://example.invalid/a"}}}`)
			case "duplicate":
				req.Tools = append(req.Tools, tool)
			case "user authority":
				tool.ToolName = "approve_constraints"
			case "unknown":
				tool.ToolName = "read_file"
			}
			calls := 0
			req.Caller = callerFunc(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
				calls++
				return finishResponse("ok"), nil
			})
			if answer, err := Run(context.Background(), req); answer != "" || err == nil || calls != 0 {
				t.Fatalf("answer=%q err=%v calls=%d", answer, err, calls)
			}
		})
	}
}

func TestConductorCallLimitAndCancellation(t *testing.T) {
	t.Run("hard call limit", func(t *testing.T) {
		req := requestFixture()
		req.MaxSteps = 2
		calls, effects := 0, 0
		req.Tools = []tools.Tool{readTool("inspect_inputs", func(context.Context, json.RawMessage) (tools.ToolResult, error) {
			effects++
			return tools.ToolResult{Content: "bounded input"}, nil
		})}
		req.Caller = callerFunc(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
			calls++
			return response("inspect_inputs", fmt.Sprintf(`{"page":%d}`, calls)), nil
		})
		if answer, err := Run(context.Background(), req); answer != "" || err == nil || calls != 2 || effects != 2 {
			t.Fatalf("answer=%q err=%v calls=%d effects=%d", answer, err, calls, effects)
		}
	})
	t.Run("cancel active inference", func(t *testing.T) {
		req := requestFixture()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		started := make(chan struct{})
		req.Caller = callerFunc(func(ctx context.Context, _ spark.ChatRequest) (*spark.ChatResponse, error) {
			close(started)
			<-ctx.Done()
			return nil, ctx.Err()
		})
		done := make(chan error, 1)
		go func() { _, err := Run(ctx, req); done <- err }()
		<-started
		cancel()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
		case <-time.After(time.Second):
			t.Fatal("Conductor did not drain")
		}
	})
}

func TestPermissionAndPortPanicsAreSafe(t *testing.T) {
	for _, kind := range []string{"authorization", "caller panic", "boundary panic", "tool panic", "ack panic"} {
		t.Run(kind, func(t *testing.T) {
			req := requestFixture()
			effects := 0
			req.Tools = []tools.Tool{readTool("delegate_role", func(context.Context, json.RawMessage) (tools.ToolResult, error) {
				if kind == "tool panic" {
					panic("private adapter data")
				}
				effects++
				return tools.ToolResult{}, nil
			})}
			if kind == "authorization" {
				req.Authorize = func(context.Context, string) error { return contract.ErrPermission }
			}
			req.Boundary = func(context.Context) (string, func() error, error) {
				if kind == "boundary panic" {
					panic("private adapter data")
				}
				return "instruction", func() error {
					if kind == "ack panic" {
						panic("private adapter data")
					}
					return nil
				}, nil
			}
			req.Caller = callerFunc(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
				if kind == "caller panic" {
					panic("private adapter data")
				}
				return response("delegate_role", `{"page":0}`), nil
			})
			answer, err := Run(context.Background(), req)
			if answer != "" || err == nil || !errors.Is(err, ErrRun) || strings.Contains(err.Error(), "private") || effects != 0 {
				t.Fatalf("answer=%q err=%v effects=%d", answer, err, effects)
			}
			if kind == "authorization" && !errors.Is(err, contract.ErrPermission) {
				t.Fatal("permission identity lost")
			}
		})
	}
}

// The executor's terminal guards protect boundaries the SDK cannot reach on
// its own (undeclared names are rejected against the descriptor list before
// dispatch, and the interaction context is cancelled by the host, not the
// SDK), so each guard is exercised directly against a prepared registry.
func TestToolExecutorExecuteTerminalFailureBranches(t *testing.T) {
	const bounded = `{"page":0}`
	cause := errors.New("host tool transport failed")
	for _, tt := range []struct {
		name    string
		call    string
		input   string
		prepare func(req *RunRequest, tool *fixtureTool, cancel context.CancelFunc)
		wantErr error
	}{
		{
			name:  "context cancelled before dispatch",
			call:  "inspect_inputs",
			input: bounded,
			prepare: func(_ *RunRequest, _ *fixtureTool, cancel context.CancelFunc) {
				cancel()
			},
			wantErr: context.Canceled,
		},
		{
			name:    "undeclared tool name",
			call:    "undeclared_remote_tool",
			input:   bounded,
			prepare: func(_ *RunRequest, _ *fixtureTool, _ context.CancelFunc) {},
			wantErr: contract.ErrPermission,
		},
		{
			name:    "finish is never host-dispatchable",
			call:    "finish",
			input:   `{"answer":"never dispatched"}`,
			prepare: func(_ *RunRequest, _ *fixtureTool, _ context.CancelFunc) {},
			wantErr: contract.ErrPermission,
		},
		{
			name:    "input violates the compiled schema",
			call:    "inspect_inputs",
			input:   `{"page":-1}`,
			prepare: func(_ *RunRequest, _ *fixtureTool, _ context.CancelFunc) {},
			wantErr: contract.ErrInvalid,
		},
		{
			name:  "context cancelled after authorization",
			call:  "inspect_inputs",
			input: bounded,
			prepare: func(req *RunRequest, _ *fixtureTool, cancel context.CancelFunc) {
				req.Authorize = func(context.Context, string) error { cancel(); return nil }
			},
			wantErr: context.Canceled,
		},
		{
			name:  "tool execution failure",
			call:  "inspect_inputs",
			input: bounded,
			prepare: func(_ *RunRequest, tool *fixtureTool, _ context.CancelFunc) {
				tool.run = func(context.Context, json.RawMessage) (tools.ToolResult, error) {
					return tools.ToolResult{}, cause
				}
			},
			wantErr: cause,
		},
		{
			name:  "unbounded tool result content",
			call:  "inspect_inputs",
			input: bounded,
			prepare: func(_ *RunRequest, tool *fixtureTool, _ context.CancelFunc) {
				tool.run = func(context.Context, json.RawMessage) (tools.ToolResult, error) {
					return tools.ToolResult{Content: strings.Repeat("x", 32<<10+1)}, nil
				}
			},
			wantErr: contract.ErrLimit,
		},
		{
			name:  "context cancelled after tool result",
			call:  "inspect_inputs",
			input: bounded,
			prepare: func(_ *RunRequest, tool *fixtureTool, cancel context.CancelFunc) {
				tool.run = func(context.Context, json.RawMessage) (tools.ToolResult, error) {
					cancel()
					return tools.ToolResult{Content: "bounded result"}, nil
				}
			},
			wantErr: context.Canceled,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req := requestFixture()
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			tool := readTool("inspect_inputs", func(context.Context, json.RawMessage) (tools.ToolResult, error) {
				return tools.ToolResult{Content: "bounded result"}, nil
			})
			req.Tools = []tools.Tool{tool}
			tt.prepare(&req, tool, cancel)
			executor, _, err := prepareTools(req)
			if err != nil {
				t.Fatalf("prepareTools() error = %v", err)
			}
			state := &decisionState{}
			executor.state = state
			result, execErr := executor.Execute(ctx, tt.call, json.RawMessage(tt.input))
			if !errors.Is(execErr, tt.wantErr) {
				t.Errorf("Execute(%q, %s) error = %v, want %v", tt.call, tt.input, execErr, tt.wantErr)
			}
			if result != (tools.ToolResult{}) {
				t.Errorf("Execute(%q, %s) result = %+v, want the zero tool result", tt.call, tt.input, result)
			}
			if !errors.Is(state.failure(), tt.wantErr) {
				t.Errorf("state.failure() = %v, want the recorded %v", state.failure(), tt.wantErr)
			}
			if remaining := executor.inFlight.Load(); remaining != 0 {
				t.Errorf("inFlight = %d after Execute returned, want 0", remaining)
			}
		})
	}
}

func TestPlannerToolFailureCategoriesAreClosedAndProseIsDiscarded(t *testing.T) {
	for _, code := range []string{"OPERATION_FAILED", "INTERRUPTED", "BUDGET_EXHAUSTED", "PLAN_SOURCE_ROLE_INVALID", "INVALID_ROLE_RESULT", "PERMISSION_DENIED", "BACKEND_UNAVAILABLE", "INPUTS_UNAVAILABLE", "IDENTITY_CONFLICT"} {
		t.Run(code, func(t *testing.T) {
			req := requestFixture()
			req.Tools = []tools.Tool{readTool("delegate_role", func(context.Context, json.RawMessage) (tools.ToolResult, error) {
				raw, _ := json.Marshal(contract.RoleFailure{Code: code, Message: "PRIVATE instruction or SQL error", Retryable: true})
				return tools.ToolResult{IsError: true, Content: string(raw)}, nil
			})}
			calls := 0
			req.Caller = callerFunc(func(_ context.Context, call spark.ChatRequest) (*spark.ChatResponse, error) {
				calls++
				if calls == 1 {
					return response("delegate_role", `{"page":0}`), nil
				}
				var found bool
				for _, message := range call.Messages {
					if strings.Contains(message.Content, "PRIVATE") || strings.Contains(message.Content, `"retryable":true`) {
						t.Fatal("untrusted failure details escaped into model context")
					}
					found = found || message.Role == "tool" && strings.Contains(message.Content, code)
				}
				if !found {
					t.Fatal("safe category was discarded")
				}
				return finishResponse("This action is unavailable; the goal remains incomplete."), nil
			})
			if _, err := Run(context.Background(), req); err != nil || calls != 2 {
				t.Fatalf("err=%v calls=%d", err, calls)
			}
		})
	}
	for _, raw := range []string{
		`private details`,
		`{"code":"UNKNOWN","message":"private","retryable":false}`,
		`{"code":"OPERATION_FAILED","message":"private","retryable":false,"scope":"expand"}`,
		`{"code":"OPERATION_FAILED","code":"INTERRUPTED","message":"private","retryable":false}`,
		`{"code":"OPERATION_FAILED","message":{},"retryable":false}`,
		`{"code":"OPERATION_FAILED","message":"private","retryable":"true"}`,
	} {
		if content := failureContent(raw); content != "The requested FFUUZZ Planner action failed." {
			t.Fatalf("malformed failure escaped boundary: %q", content)
		}
	}
}

func TestToolCancellationPreventsNextModelOrFinish(t *testing.T) {
	req := requestFixture()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	calls, effects := 0, 0
	req.Tools = []tools.Tool{readTool("request_task_stop", func(context.Context, json.RawMessage) (tools.ToolResult, error) {
		effects++
		cancel()
		return tools.ToolResult{Content: `{"accepted":true}`}, nil
	})}
	req.Caller = callerFunc(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
		calls++
		if calls == 1 {
			return response("request_task_stop", `{"page":0}`), nil
		}
		return finishResponse("This must never be accepted."), nil
	})
	if answer, err := Run(ctx, req); answer != "" || !errors.Is(err, context.Canceled) || calls != 1 || effects != 1 {
		t.Fatalf("answer=%q err=%v calls=%d effects=%d", answer, err, calls, effects)
	}
}
