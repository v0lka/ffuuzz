package roles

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

type runnerCallerFunc func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error)

func (f runnerCallerFunc) Call(ctx context.Context, req spark.ChatRequest) (*spark.ChatResponse, error) {
	return f(ctx, req)
}

type fixtureRunnerTool struct {
	tools.BaseTool
	run func(context.Context, json.RawMessage) (tools.ToolResult, error)
}

func (f *fixtureRunnerTool) Execute(ctx context.Context, input json.RawMessage) (tools.ToolResult, error) {
	return f.run(ctx, input)
}

func runnerFixture(t *testing.T, role string) (RunRequest, string) {
	t.Helper()
	profiles, err := LoadProfiles()
	if err != nil {
		t.Fatal(err)
	}
	answer := string(encodeContract(t, contractResult(t, role)))
	return RunRequest{Profile: profiles[role], Input: encodeContract(t, contractInput(role)), ModelIdentity: "openai/fixture-model",
		ContextTokens: 32768, OutputTokens: 2048, Authorize: func(context.Context, string) error { return nil }}, answer
}

func runnerResponse(name string, input []byte) *spark.ChatResponse {
	return &spark.ChatResponse{Model: "fixture-model", StopReason: "tool_use", Message: spark.Message{Role: "assistant",
		ToolCalls: []spark.ToolCall{{ID: "fixture-call", Name: name, Input: input}}}}
}

func runnerFinishResponse(t *testing.T, answer string) *spark.ChatResponse {
	t.Helper()
	return runnerResponse("finish", encodeContract(t, map[string]string{"answer": answer}))
}

func runnerReadTool(name string, fn func(context.Context, json.RawMessage) (tools.ToolResult, error)) *fixtureRunnerTool {
	return &fixtureRunnerTool{BaseTool: tools.BaseTool{ToolName: name, ToolDescription: "Read selected task inputs.",
		ToolGroup: tools.GroupRemoteRead, Policy: tools.PolicyAlwaysAllow,
		Schema: json.RawMessage(`{"type":"object","properties":{"page":{"type":"integer","minimum":0}},"required":["page"],"additionalProperties":false}`)}, run: fn}
}

func TestRunnerNativeSDKToolThenExplicitFinishForFourRoles(t *testing.T) {
	for role, name := range map[string]string{"recon": "inspect_inputs", "fuzzer": "get_mutation_catalog", "triage": "list_findings", "reporter": "get_task_report_input"} {
		t.Run(role, func(t *testing.T) {
			req, answer := runnerFixture(t, role)
			calls, executions, authorizations := 0, 0, 0
			req.Authorize = func(_ context.Context, tool string) error {
				if tool != name {
					t.Errorf("authorized undeclared tool %s", tool)
				}
				authorizations++
				return nil
			}
			req.Tools = []tools.Tool{runnerReadTool(name, func(context.Context, json.RawMessage) (tools.ToolResult, error) {
				executions++
				return tools.ToolResult{Content: `{"facts":["bounded selected evidence"]}`}, nil
			})}
			req.Caller = runnerCallerFunc(func(_ context.Context, call spark.ChatRequest) (*spark.ChatResponse, error) {
				calls++
				if call.MaxTokens != req.OutputTokens || len(call.Tools) != 2 || call.Tools[0].Name != name || call.Tools[1].Name != "finish" {
					t.Errorf("wrong admitted descriptors: %#v", call.Tools)
				}
				if calls == 1 {
					if len(call.Messages) != 2 || call.Messages[0].Role != "system" || call.Messages[1].Role != "user" {
						t.Errorf("unexpected inherited history: %#v", call.Messages)
					}
					return runnerResponse(name, []byte(`{"page":0}`)), nil
				}
				last := call.Messages[len(call.Messages)-1]
				if last.Role != "tool" || !strings.Contains(last.Content, "<untrusted-content") {
					t.Errorf("tool output was not isolated: %#v", last)
				}
				return runnerFinishResponse(t, answer), nil
			})
			result, err := Run(context.Background(), req)
			if err != nil || result == nil || result.Outcome != "ready" || calls != 2 || executions != 1 || authorizations != 1 {
				t.Fatalf("result=%#v err=%v calls=%d executions=%d auth=%d", result, err, calls, executions, authorizations)
			}
		})
	}
}

func TestRunnerTriageAcceptsOnlySuppliedAuthorizedAttemptTools(t *testing.T) {
	for _, name := range []string{"reproduce_finding", "get_reproduction_attempt", "wait_reproduction_attempt", "stop_reproduction"} {
		t.Run(name, func(t *testing.T) {
			req, answer := runnerFixture(t, "triage")
			calls, executions, authorizations := 0, 0, 0
			tool := runnerReadTool(name, func(context.Context, json.RawMessage) (tools.ToolResult, error) {
				executions++
				return tools.ToolResult{Content: `{"attempt_ref":"` + contractID + `","state":"reserved"}`}, nil
			})
			if name == "reproduce_finding" || name == "stop_reproduction" {
				tool.ToolGroup = tools.GroupRemoteWrite
			}
			req.Tools = []tools.Tool{tool}
			req.Authorize = func(_ context.Context, observed string) error {
				if observed != name {
					t.Errorf("unexpected authorization: %s", observed)
				}
				authorizations++
				return nil
			}
			req.Caller = runnerCallerFunc(func(_ context.Context, call spark.ChatRequest) (*spark.ChatResponse, error) {
				calls++
				if len(call.Tools) != 2 || call.Tools[0].Name != name {
					t.Errorf("tool descriptor escaped the supplied set: %#v", call.Tools)
				}
				if calls == 1 {
					return runnerResponse(name, []byte(`{"page":0}`)), nil
				}
				return runnerFinishResponse(t, answer), nil
			})
			result, err := Run(context.Background(), req)
			if err != nil || result == nil || calls != 2 || executions != 1 || authorizations != 1 {
				t.Fatal("authorized attempt tool did not use the native runner", result, err, calls, executions, authorizations)
			}
		})
	}
}

func TestRunnerFreshStateAndNoAmbientCapabilities(t *testing.T) {
	req, answer := runnerFixture(t, "recon")
	var calls atomic.Int64
	type privateKey struct{}
	ctx := tools.WithWorkspacePathNoProbe(context.WithValue(context.Background(), privateKey{}, "ambient secret"), "/private/tmp/untrusted-workspace")
	req.Caller = runnerCallerFunc(func(ctx context.Context, call spark.ChatRequest) (*spark.ChatResponse, error) {
		calls.Add(1)
		if ctx.Value(privateKey{}) != nil || tools.WorkspacePathFrom(ctx) != "" || len(call.Messages) != 2 || len(call.Tools) != 1 {
			return nil, errors.New("ambient context or shared history")
		}
		return runnerFinishResponse(t, answer), nil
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
		t.Fatal("caller state was shared by executors")
	}
}

func TestRunnerRejectsImplicitOrMalformedCompletionAndToolsBeforeEffects(t *testing.T) {
	for name, response := range map[string]*spark.ChatResponse{
		"implicit":         {Model: "fixture-model", StopReason: "end_turn", Message: spark.Message{Role: "assistant", Content: `{"schema_version":1}`}},
		"redelegate":       runnerResponse("delegate_role", []byte(`{}`)),
		"batch":            runnerResponse("batch", []byte(`{"calls":[]}`)),
		"unknown":          runnerResponse("bash_exec", []byte(`{"command":"false"}`)),
		"missing args":     runnerResponse("inspect_inputs", []byte(`{}`)),
		"extra args":       runnerResponse("inspect_inputs", []byte(`{"page":0,"path":"secret"}`)),
		"duplicate args":   runnerResponse("inspect_inputs", []byte(`{"page":0,"page":1}`)),
		"trailing args":    runnerResponse("inspect_inputs", []byte(`{"page":0}{}`)),
		"wrong args":       runnerResponse("inspect_inputs", []byte(`{"page":-1}`)),
		"extra finish":     runnerResponse("finish", []byte(`{"answer":"{}","other":true}`)),
		"malformed result": runnerResponse("finish", []byte(`{"answer":"prose {}"}`)),
		"other model":      {Model: "other-model", StopReason: "tool_use", Message: spark.Message{Role: "assistant", ToolCalls: []spark.ToolCall{{ID: "id", Name: "inspect_inputs", Input: []byte(`{"page":0}`)}}}},
	} {
		t.Run(name, func(t *testing.T) {
			req, _ := runnerFixture(t, "recon")
			var calls, effects int
			req.Tools = []tools.Tool{runnerReadTool("inspect_inputs", func(context.Context, json.RawMessage) (tools.ToolResult, error) {
				effects++
				return tools.ToolResult{}, nil
			})}
			req.Caller = runnerCallerFunc(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) { calls++; return response, nil })
			result, err := Run(context.Background(), req)
			if result != nil || !errors.Is(err, contract.ErrInvalid) && !errors.Is(err, contract.ErrPermission) || effects != 0 || calls != 1 {
				t.Fatalf("result=%#v err=%v calls=%d effects=%d", result, err, calls, effects)
			}
		})
	}
}

func TestRunnerPerCallPermissionDenialRetainsIdentityWithoutEffect(t *testing.T) {
	req, _ := runnerFixture(t, "recon")
	effects := 0
	req.Tools = []tools.Tool{runnerReadTool("inspect_inputs", func(context.Context, json.RawMessage) (tools.ToolResult, error) {
		effects++
		return tools.ToolResult{}, nil
	})}
	req.Caller = runnerCallerFunc(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
		return runnerResponse("inspect_inputs", []byte(`{"page":0}`)), nil
	})
	req.Authorize = func(context.Context, string) error {
		return fmt.Errorf("sensitive authorization details: %w", contract.ErrPermission)
	}
	_, err := Run(context.Background(), req)
	if !errors.Is(err, contract.ErrPermission) || effects != 0 || strings.Contains(err.Error(), "sensitive") {
		t.Fatalf("err=%v effects=%d", err, effects)
	}
}

func TestRunnerRejectsWideningProfilesToolsAndSchemasBeforeInference(t *testing.T) {
	for _, kind := range []string{"role tool", "triage foreign write", "group", "duplicate", "missing group", "invalid schema", "external schema", "nil tool", "all profile", "step override", "policy confirmation"} {
		t.Run(kind, func(t *testing.T) {
			req, _ := runnerFixture(t, "recon")
			tool := runnerReadTool("inspect_inputs", func(context.Context, json.RawMessage) (tools.ToolResult, error) {
				t.Error("effect occurred")
				return tools.ToolResult{}, nil
			})
			req.Tools = []tools.Tool{tool}
			switch kind {
			case "role tool":
				tool.ToolName = "start_campaign"
			case "triage foreign write":
				req, _ = runnerFixture(t, "triage")
				tool.ToolName, tool.ToolGroup = "start_campaign", tools.GroupRemoteWrite
				req.Tools = []tools.Tool{tool}
			case "group":
				tool.ToolGroup = tools.GroupExecute
			case "duplicate":
				req.Tools = append(req.Tools, tool)
			case "missing group":
				tool.ToolGroup = ""
			case "invalid schema":
				tool.Schema = []byte(`{"type":"object","properties":{"x":{}} ,"additionalProperties":true}`)
			case "external schema":
				tool.Schema = []byte(`{"type":"object","properties":{"x":{"$ref":"file:///secret"}}}`)
			case "nil tool":
				req.Tools = []tools.Tool{nil}
			case "all profile":
				req.Profile.Preference = nil
			case "step override":
				req.Profile.MaxSteps = 13
			case "policy confirmation":
				tool.Policy = tools.PolicyUserConfirm
			}
			req.Caller = runnerCallerFunc(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
				t.Error("inference occurred")
				return nil, nil
			})
			if result, err := Run(context.Background(), req); err == nil || result != nil {
				t.Fatalf("accepted widened execution: %#v, %v", result, err)
			}
		})
	}
}

func TestRunnerCancellationDrainsNativeCollector(t *testing.T) {
	req, _ := runnerFixture(t, "recon")
	entered := make(chan struct{})
	req.Caller = runnerCallerFunc(func(ctx context.Context, _ spark.ChatRequest) (*spark.ChatResponse, error) {
		close(entered)
		<-ctx.Done()
		return nil, ctx.Err()
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() { _, err := Run(ctx, req); result <- err }()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("caller did not start")
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) || !errors.Is(err, ErrRun) {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("native result collector did not drain")
	}
}

func TestRunnerNoStepExtensionsOrImplicitRetries(t *testing.T) {
	req, _ := runnerFixture(t, "recon")
	req.Profile.MaxSteps = 2
	calls, effects := 0, 0
	req.Tools = []tools.Tool{runnerReadTool("inspect_inputs", func(context.Context, json.RawMessage) (tools.ToolResult, error) {
		effects++
		return tools.ToolResult{Content: "A sufficiently long factual observation of selected inputs."}, nil
	})}
	req.Caller = runnerCallerFunc(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
		calls++
		return runnerResponse("inspect_inputs", []byte(fmt.Sprintf(`{"page":%d}`, calls))), nil
	})
	result, err := Run(context.Background(), req)
	if err == nil || result != nil || calls != 2 || effects != 2 {
		t.Fatalf("result=%#v err=%v calls=%d effects=%d", result, err, calls, effects)
	}
}

func TestRunnerPanicAndToolFailureDoNotLeakOrClaimSuccess(t *testing.T) {
	for _, kind := range []string{"caller panic", "tool panic", "tool error", "tool result error", "oversized output"} {
		t.Run(kind, func(t *testing.T) {
			req, answer := runnerFixture(t, "recon")
			req.Tools = []tools.Tool{runnerReadTool("inspect_inputs", func(context.Context, json.RawMessage) (tools.ToolResult, error) {
				switch kind {
				case "tool panic":
					panic("sensitive tool panic")
				case "tool error":
					return tools.ToolResult{}, errors.New("sensitive SQL failure")
				case "tool result error":
					return tools.ToolResult{Content: "sensitive provider token", IsError: true}, nil
				case "oversized output":
					return tools.ToolResult{Content: strings.Repeat("x", 32769)}, nil
				}
				return tools.ToolResult{}, nil
			})}
			calls := 0
			req.Caller = runnerCallerFunc(func(_ context.Context, call spark.ChatRequest) (*spark.ChatResponse, error) {
				calls++
				if kind == "caller panic" {
					panic("sensitive caller panic")
				}
				if calls == 1 {
					return runnerResponse("inspect_inputs", []byte(`{"page":0}`)), nil
				}
				for _, message := range call.Messages {
					if strings.Contains(message.Content, "sensitive") {
						t.Error("tool error details leaked to model")
					}
				}
				return runnerFinishResponse(t, answer), nil
			})
			result, err := Run(context.Background(), req)
			if kind == "tool result error" {
				if err != nil || result == nil || calls != 2 {
					t.Fatalf("domain failure observation: result=%#v err=%v calls=%d", result, err, calls)
				}
			} else if err == nil || result != nil || strings.Contains(err.Error(), "sensitive") || calls != 1 {
				t.Fatalf("result=%#v err=%v calls=%d", result, err, calls)
			}
		})
	}
}
