package planner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
	spark "github.com/v0lka/sp4rk/llm"
	"github.com/v0lka/sp4rk/tools"
)

const readProgressStep = "11111111-1111-4111-8111-111111111111"

func readProgressPacket() map[string]any {
	return map[string]any{
		"goal_version": 1, "plan_version": 1, "phase": "executing", "state": "running", "execution_allowed": true,
		"user_messages": []any{}, "input_refs": []string{}, "approved_constraints_ref": "accepted",
		"execution_context": map[string]any{
			"current_plan_version": 1, "plan_step_count": 2, "candidate_count": 1,
			"candidate_steps":    []any{map[string]any{"id": "next-step", "role": "recon"}},
			"owned_work_pending": false, "failed_step_count": 0, "failed_steps": []any{},
		},
	}
}

func readProgressJSON(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func readProgressResult(t *testing.T, stepID, status string, cleanup bool, summary string) string {
	t.Helper()
	return readProgressJSON(t, map[string]any{
		"observation": map[string]any{"step_id": stepID, "delegation_id": "retained-delegation", "status": status, "cleanup_pending": cleanup},
		"result":      map[string]any{"outcome": "ready", "summary": summary}, "data_omitted": false,
	})
}

func readProgressArgs(t *testing.T, raw string) any {
	t.Helper()
	value, err := roles.ParseToolJSON([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func stepReadTool(content string) *fixtureTool {
	return &fixtureTool{BaseTool: tools.BaseTool{
		ToolName: "get_step_result", ToolDescription: "Read a committed task-owned step result.",
		ToolGroup: tools.GroupRemoteRead, Policy: tools.PolicyAlwaysAllow,
		Schema: json.RawMessage(`{"type":"object","properties":{"step_id":{"type":"string"}},"required":["step_id"],"additionalProperties":false}`),
	}, run: func(context.Context, json.RawMessage) (tools.ToolResult, error) {
		return tools.ToolResult{Content: content}, nil
	}}
}

// The read_progress correction envelope belongs to the host alone. When a
// correction is pending and the boundary packet already carries that key, the
// projection is unusable: the interaction fails instead of double-correcting.
func TestNativeBoundaryEnvelopeConflictFailsBeforeNextInference(t *testing.T) {
	req := requestFixture()
	req.Mode = ModeExecution
	calls, boundaries, acknowledgements := 0, 0, 0
	original := readProgressResult(t, readProgressStep, "completed", false, "Retained evidence")
	req.Tools = []tools.Tool{stepReadTool(original)}
	req.Boundary = func(context.Context) (string, func() error, error) {
		boundaries++
		packet := readProgressPacket()
		if boundaries >= 3 {
			packet["read_progress"] = map[string]string{"code": "NO_READ_PROGRESS"}
		}
		return readProgressJSON(t, packet), func() error { acknowledgements++; return nil }, nil
	}
	req.Caller = callerFunc(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
		calls++
		return response("get_step_result", `{"step_id":"`+readProgressStep+`"}`), nil
	})
	result, err := RunInteraction(context.Background(), req)
	if !errors.Is(err, contract.ErrInvalid) || result != (RunResult{}) {
		t.Fatalf("RunInteraction() = %+v, %v; want contract.ErrInvalid", result, err)
	}
	if calls != 2 || boundaries != 3 || acknowledgements != 2 {
		t.Fatalf("calls = %d, boundaries = %d, acknowledgements = %d; want 2, 3 and 2 (no third inference, no third ack)", calls, boundaries, acknowledgements)
	}
}

func TestNativeUnchangedTerminalReadCorrectsOnceWithoutRewritingEvidence(t *testing.T) {
	for _, finishAfterCorrection := range []bool{false, true} {
		t.Run(fmt.Sprintf("native_finish_%t", finishAfterCorrection), func(t *testing.T) {
			req := requestFixture()
			req.Mode = ModeExecution
			calls, reads, boundaries, acknowledgements, authorized := 0, 0, 0, 0, 0
			original := readProgressResult(t, readProgressStep, "completed", false, "Committed evidence must remain intact")
			reader := stepReadTool(original)
			reader.run = func(context.Context, json.RawMessage) (tools.ToolResult, error) {
				reads++
				if acknowledgements != reads || authorized != reads {
					t.Fatal("read bypassed current acknowledgement or authorization")
				}
				return tools.ToolResult{Content: original}, nil
			}
			req.Tools = []tools.Tool{reader}
			req.Authorize = func(context.Context, string) error { authorized++; return nil }
			req.Boundary = func(context.Context) (string, func() error, error) {
				boundaries++
				packet := readProgressPacket()
				// Inference accounting and ACK consumption cannot make a stale
				// read count as changed task evidence.
				packet["revision"], packet["usage"] = boundaries, map[string]int{"model_calls": boundaries}
				if boundaries == 1 {
					packet["user_messages"] = []any{map[string]string{"id": "first-guidance", "text": "Keep all required checks"}}
				}
				packet["execution_context"].(map[string]any)["next_plan_version"] = boundaries
				packet["execution_context"].(map[string]any)["replan_budget_available"] = boundaries%2 == 0
				packet["execution_context"].(map[string]any)["truncated"] = boundaries%2 == 0
				packet["new_step_ids"] = []string{fmt.Sprintf("unused-choice-%d", boundaries)}
				return readProgressJSON(t, packet), func() error { acknowledgements++; return nil }, nil
			}
			req.Caller = callerFunc(func(_ context.Context, request spark.ChatRequest) (*spark.ChatResponse, error) {
				calls++
				latest := request.Messages[len(request.Messages)-1]
				var boundary map[string]json.RawMessage
				if latest.Role != "user" || json.Unmarshal([]byte(latest.Content), &boundary) != nil || boundary["phase"] == nil {
					t.Fatal("fresh authority packet was replaced by an unrecognized nudge")
				}
				if (boundary["read_progress"] != nil) != (calls == 3) {
					t.Fatal("read correction was absent, early or repeated", calls, latest.Content)
				}
				if calls == 3 {
					var correction contract.RoleFailure
					if json.Unmarshal(boundary["read_progress"], &correction) != nil || correction.Code != "NO_READ_PROGRESS" || correction.Message != NoReadProgressMessage || correction.Retryable {
						t.Fatal("correction was not fixed safe host guidance", correction)
					}
					evidence := 0
					for _, message := range request.Messages {
						if message.Role == "tool" {
							evidence++
							if !strings.Contains(message.Content, original) || strings.Contains(message.Content, "NO_READ_PROGRESS") {
								t.Fatal("successful native tool evidence was rewritten", message.Content)
							}
						}
					}
					if evidence != 2 {
						t.Fatal("native read history was dropped", evidence)
					}
					if finishAfterCorrection {
						return finishResponse("The committed evidence is retained; remaining work is incomplete."), nil
					}
				}
				if calls > 3 {
					t.Fatal("unchanged terminal reads dispatched another model decision")
				}
				return response("get_step_result", ` { "step_id" : "`+readProgressStep+`" } `), nil
			})
			result, err := RunInteraction(context.Background(), req)
			wantReads := 3
			if finishAfterCorrection {
				wantReads = 2
				if err != nil || result.Outcome != OutcomeFinished || result.Answer == "" {
					t.Fatal("native finish after the correction did not remain available", result, err)
				}
			} else if !errors.Is(err, contract.ErrReadNoProgress) || result != (RunResult{}) {
				t.Fatal("read loop fabricated a finish or used an unrelated failure", result, err)
			}
			if calls != 3 || reads != wantReads || boundaries != 3 || acknowledgements != 3 || authorized != wantReads {
				t.Fatal("read guard changed native dispatch or ACK accounting", calls, reads, boundaries, acknowledgements, authorized)
			}
		})
	}
}

func TestReadProgressCanonicalEvidenceAndChangedResults(t *testing.T) {
	var progress plannerReadProgress
	packet := readProgressJSON(t, readProgressPacket())
	if _, err := progress.boundary(packet); err != nil {
		t.Fatal(err)
	}
	args := readProgressArgs(t, `{"step_id":"`+readProgressStep+`"}`)
	first := readProgressResult(t, readProgressStep, "failed", false, "Original committed failure")
	if progress.observe(args, first) != nil || progress.observe(readProgressArgs(t, ` { "step_id" : "`+readProgressStep+`" } `), first) != nil {
		t.Fatal("initial reads failed")
	}
	if correction, err := progress.boundary(packet); err != nil || !strings.Contains(correction, "NO_READ_PROGRESS") {
		t.Fatal("canonical duplicate did not receive its correction", correction, err)
	}
	// Different byte formatting and object-key order cannot evade equality.
	var reordered any
	_ = json.Unmarshal([]byte(first), &reordered)
	pretty, _ := json.MarshalIndent(reordered, "", "  ")
	if !errors.Is(progress.observe(args, string(pretty)), contract.ErrReadNoProgress) {
		t.Fatal("equivalent committed evidence evaded the bounded stop")
	}
	changed := readProgressResult(t, readProgressStep, "failed", false, "New committed failure evidence")
	if err := progress.observe(args, changed); err != nil {
		t.Fatal("a changed actual result was treated as a duplicate", err)
	}
	otherStep := "22222222-2222-4222-8222-222222222222"
	otherArgs := readProgressArgs(t, `{"step_id":"`+otherStep+`"}`)
	if err := progress.observe(otherArgs, readProgressResult(t, otherStep, "completed", false, "Other step")); err != nil {
		t.Fatal("another step inherited a duplicate count", err)
	}
}

func TestReadProgressNewTaskFactsAndGuidanceResetOnlyReadGuard(t *testing.T) {
	for _, change := range []string{"goal", "plan", "execution", "new_guidance"} {
		t.Run(change, func(t *testing.T) {
			state := decisionState{rejectedPlans: 2}
			packet := readProgressPacket()
			packet["user_messages"] = []any{map[string]string{"id": "original", "text": "Original exact instruction"}}
			original := readProgressJSON(t, packet)
			_, _ = state.readProgress.boundary(original)
			args := readProgressArgs(t, `{"step_id":"`+readProgressStep+`"}`)
			result := readProgressResult(t, readProgressStep, "completed", false, "Same evidence")
			_ = state.readProgress.observe(args, result)
			_ = state.readProgress.observe(args, result)
			switch change {
			case "goal":
				packet["goal_version"] = 2
			case "plan":
				packet["plan_version"] = 2
			case "execution":
				packet["execution_context"].(map[string]any)["candidate_count"] = 0
			case "new_guidance":
				packet["user_messages"] = []any{map[string]string{"id": "new-guidance", "text": "Inspect the evidence for a new question"}}
			}
			updated := readProgressJSON(t, packet)
			if boundary, err := state.readProgress.boundary(updated); err != nil || boundary != updated {
				t.Fatal("changed trusted facts retained an obsolete correction", boundary, err)
			}
			if err := state.readProgress.observe(args, result); err != nil || state.rejectedPlans != 2 {
				t.Fatal("meaningful changes did not reset reads or altered the proposal guard", err, state.rejectedPlans)
			}
		})
	}
}

func TestReadProgressPendingCleanupUnknownAndMissingAuthorityRemainPollable(t *testing.T) {
	for _, scenario := range []string{"running", "unknown", "cleanup", "owned_work", "missing_status", "missing_cleanup", "missing_authority", "wrong_step"} {
		t.Run(scenario, func(t *testing.T) {
			var progress plannerReadProgress
			packet := readProgressPacket()
			if scenario == "owned_work" {
				packet["execution_context"].(map[string]any)["owned_work_pending"] = true
			}
			if scenario == "missing_authority" {
				delete(packet, "execution_context")
			}
			boundary := readProgressJSON(t, packet)
			_, _ = progress.boundary(boundary)
			status := "completed"
			if scenario == "running" || scenario == "unknown" {
				status = scenario
			}
			content := readProgressResult(t, readProgressStep, status, scenario == "cleanup", "Current observed evidence")
			var result map[string]any
			_ = json.Unmarshal([]byte(content), &result)
			observation := result["observation"].(map[string]any)
			if scenario == "missing_status" {
				delete(observation, "status")
			}
			if scenario == "missing_cleanup" {
				delete(observation, "cleanup_pending")
			}
			if scenario == "wrong_step" {
				observation["step_id"] = "foreign-step"
			}
			args := readProgressArgs(t, `{"step_id":"`+readProgressStep+`"}`)
			for i := 0; i < 5; i++ {
				if err := progress.observe(args, readProgressJSON(t, result)); err != nil {
					t.Fatal("legitimate pending/unknown observation was blocked", err)
				}
				if next, err := progress.boundary(boundary); err != nil || next != boundary {
					t.Fatal("ineligible observations received a no-progress correction", next, err)
				}
			}
		})
	}
}

func TestReadProgressCorrectionOverflowPreservesAuthorityAndGuidance(t *testing.T) {
	var progress plannerReadProgress
	packet := readProgressPacket()
	packet["user_messages"] = []any{map[string]string{"id": "required-guidance", "text": "Preserve this complete user instruction <exactly>"}}
	packet["padding"] = ""
	base := readProgressJSON(t, packet)
	packet["padding"] = strings.Repeat("x", (32<<10)-len(base))
	original := readProgressJSON(t, packet)
	if len(original) != 32<<10 {
		t.Fatal("fixture does not fill the existing authority envelope", len(original))
	}
	_, _ = progress.boundary(original)
	args := readProgressArgs(t, `{"step_id":"`+readProgressStep+`"}`)
	content := readProgressResult(t, readProgressStep, "completed", false, "Committed evidence")
	_ = progress.observe(args, content)
	_ = progress.observe(args, content)
	if corrected, err := progress.boundary(original); !errors.Is(err, contract.ErrLimit) || corrected != "" || readProgressJSON(t, packet) != original {
		t.Fatal("overflow dropped authority, original user guidance or the bounded failure", corrected, err)
	}
}

func TestNativeOtherReadPagesNeverAcquireTerminalStepReadGuard(t *testing.T) {
	for _, name := range []string{"get_task_context", "inspect_inputs"} {
		t.Run(name, func(t *testing.T) {
			req := requestFixture()
			calls := 0
			req.Boundary = func(context.Context) (string, func() error, error) {
				return readProgressJSON(t, readProgressPacket()), func() error { return nil }, nil
			}
			req.Tools = []tools.Tool{readTool(name, func(context.Context, json.RawMessage) (tools.ToolResult, error) {
				return tools.ToolResult{Content: readProgressResult(t, readProgressStep, "completed", false, "Page evidence")}, nil
			})}
			req.Caller = callerFunc(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
				calls++
				if calls <= 4 {
					return response(name, fmt.Sprintf(`{"page":%d}`, calls%2)), nil
				}
				return finishResponse("The selected pages have been read."), nil
			})
			if result, err := RunInteraction(context.Background(), req); err != nil || result.Outcome != OutcomeFinished || calls != 5 {
				t.Fatal("ordinary reads/pagination acquired a step-result no-progress failure", result, err, calls)
			}
		})
	}
}

func TestNativeStopBeforeReadCorrectionPreventsAnotherInference(t *testing.T) {
	req := requestFixture()
	calls, reads := 0, 0
	reader := stepReadTool(readProgressResult(t, readProgressStep, "completed", false, "Retained evidence"))
	run := reader.run
	reader.run = func(ctx context.Context, raw json.RawMessage) (tools.ToolResult, error) {
		reads++
		return run(ctx, raw)
	}
	req.Tools = []tools.Tool{reader}
	req.Boundary = func(context.Context) (string, func() error, error) {
		if reads == 2 {
			return "", nil, contract.ErrStopped
		}
		return readProgressJSON(t, readProgressPacket()), func() error { return nil }, nil
	}
	req.Caller = callerFunc(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
		calls++
		return response("get_step_result", `{"step_id":"`+readProgressStep+`"}`), nil
	})
	if result, err := RunInteraction(context.Background(), req); !errors.Is(err, contract.ErrStopped) || result != (RunResult{}) || calls != 2 || reads != 2 {
		t.Fatal("pending correction bypassed Stop or fabricated a finish", result, err, calls, reads)
	}
}
