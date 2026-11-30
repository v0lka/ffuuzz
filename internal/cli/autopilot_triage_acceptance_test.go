package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/autopilot"
	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/policy"
	"ffuuzz/internal/autopilot/roles"
	"ffuuzz/internal/config"
	"ffuuzz/internal/llm"
	"github.com/rs/zerolog"
)

// Model responses and target I/O are scripted. Everything between those two
// boundaries is the production composition, including native sp4rk execution,
// evidence capture, artifact preparation, SQL accounting and role completion.
func triageAcceptancePlanner(t *testing.T, f *triageAcceptanceFixture, handler func(http.ResponseWriter, *http.Request, int32, []byte)) (*autopilot.Planner, *atomic.Int32) {
	t.Helper()
	calls := &atomic.Int32{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		for _, private := range []string{"PRIVATE_", f.artifactPath, "fixture.invalid", "claim_id", "request_key"} {
			if strings.Contains(string(raw), private) {
				t.Errorf("private execution data reached model: %s", private)
			}
		}
		handler(w, r, calls.Add(1), raw)
	}))
	t.Cleanup(server.Close)
	registry, err := llm.NewRegistry(config.LLMConfig{}, []config.LLMBackendConfig{{ID: "fixture", Config: config.LLMConfig{Enabled: true, Model: "triage-acceptance", BaseURL: server.URL + "/v1", MaxTokens: 2048, Timeout: 5 * time.Second}}}, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	ports, err := autopilotRolePorts(f.service, f.ops, f.campaigns)
	if err != nil {
		t.Fatal(err)
	}
	planner, err := autopilotPlanner(f.service, registry, autopilot.PlannerOptions{ContextTokens: 32768}, ports)
	if err != nil {
		t.Fatal(err)
	}
	return planner, calls
}

func triageAcceptanceReply(t *testing.T, w http.ResponseWriter, call int32, name string, args any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(map[string]any{"model": "triage-acceptance", "choices": []any{map[string]any{"finish_reason": "tool_calls", "message": map[string]any{"role": "assistant", "content": "", "tool_calls": []any{map[string]any{"id": fmt.Sprintf("acceptance-%d", call), "type": "function", "function": map[string]any{"name": name, "arguments": string(rolePipelineJSON(t, args))}}}}}}, "usage": map[string]int{"prompt_tokens": 100, "completion_tokens": 30}}); err != nil {
		t.Error(err)
	}
}

func triageAcceptanceObservation(t *testing.T, raw []byte) triageAttemptToolObservation {
	t.Helper()
	var request struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(raw, &request); err != nil {
		t.Error(err)
		return triageAttemptToolObservation{}
	}
	for i := len(request.Messages) - 1; i >= 0; i-- {
		message := request.Messages[i]
		// Native injection defense wraps untrusted tool observations in tags.
		content := message.Content
		if strings.HasPrefix(content, "<untrusted-content ") {
			if start := strings.IndexByte(content, '>'); start >= 0 {
				content = strings.TrimSuffix(strings.TrimSpace(content[start+1:]), "</untrusted-content>")
			}
		}
		var observation triageAttemptToolObservation
		if message.Role == "tool" && json.Unmarshal([]byte(content), &observation) == nil && observation.AttemptRef != "" {
			return observation
		}
	}
	t.Error("native SDK did not deliver attempt observation to model")
	return triageAttemptToolObservation{}
}

func triageAcceptanceRecords(t *testing.T, f *triageAcceptanceFixture) []contract.ReproductionAttempt {
	t.Helper()
	records, err := f.service.ListReproductionAttempts(context.Background(), f.task, contract.MaxTaskAttempts, 0)
	if err != nil {
		t.Fatal(err)
	}
	return records
}

func triageAcceptanceResult(t *testing.T, f *triageAcceptanceFixture, outcome string, attempts []string) contract.RoleResult {
	t.Helper()
	limitations := []string{}
	if outcome == "partial" {
		limitations = []string{"The selected attempt does not establish a conclusive detector verdict."}
	}
	return contract.RoleResult{SchemaVersion: 1, Outcome: outcome, Summary: "Selected attempt assessed", Data: rolePipelineJSON(t, roles.TriageData{FindingRefs: []string{f.finding}, EvidenceRefs: []string{f.evidence}, AttemptRefs: attempts, Assessments: []roles.Assessment{{FindingRef: f.finding, EvidenceRefs: []string{f.evidence}, Interpretation: "Interpretation only; detector facts are in the attempt journal."}}}), Limitations: limitations, Questions: []string{}}
}

func triageAcceptanceDelegation(t *testing.T, f *triageAcceptanceFixture) contract.Delegation {
	t.Helper()
	view, err := f.service.Get(context.Background(), f.task)
	if err != nil {
		t.Fatal(err)
	}
	for _, delegation := range view.Document.Delegations {
		if delegation.StepID == f.step {
			return delegation
		}
	}
	t.Fatal("Triage delegation was not accepted")
	return contract.Delegation{}
}

func triageAcceptanceAccounting(t *testing.T, f *triageAcceptanceFixture, calls int32, sends int64) {
	t.Helper()
	budget, err := f.store.GetBudget(context.Background(), f.task)
	if err != nil || budget.Outstanding != 0 || budget.Usage.TargetAttempts != sends || budget.Usage.ModelCalls != int64(calls) || f.sends.Load() != sends {
		t.Fatal("whole-role accounting did not settle exactly", budget, f.sends.Load(), err)
	}
	finding, err := f.database.NewFindingStore(zerolog.Nop()).GetByID(context.Background(), f.finding)
	if err != nil || finding.ReproduceAttemptID != "" || finding.ReproduceStatus != "" || finding.ReproduceResult != nil {
		t.Fatal("task attempt changed the manual reproduction projection", finding, err)
	}
	view, err := f.service.Get(context.Background(), f.task)
	if err != nil || view.Document.Task.Usage.ChildLaunches != 1 {
		t.Fatal("role launch accounting was lost", err)
	}
	for _, action := range view.Document.Actions {
		if action.Status == "running" || action.Status == "reserved" || action.Status == "unknown" {
			t.Fatal("role returned with unresolved action", action)
		}
	}
	for _, resource := range view.Document.Resources {
		if resource.Status != "terminal" && resource.Status != "cancelled" && resource.Status != "failed" && resource.Status != "interrupted" {
			t.Fatal("role returned with unresolved resource", resource)
		}
	}
	var bundles int
	if err := f.database.DB.Get(&bundles, `SELECT COUNT(*) FROM autopilot_snapshots WHERE task_id=$1 AND kind='triage_evidence'`, f.task); err != nil || bundles != 1 {
		t.Fatal("evidence was not published exactly once", bundles, err)
	}
}

func TestLiveAutopilotActiveTriageWholeRoleFactsAndRetry(t *testing.T) {
	for _, mode := range []string{"reproduced", "not_reproduced", "inconclusive", "missing_artifact", "missing_attempt_ref", "invented_attempt_ref"} {
		t.Run(mode, func(t *testing.T) {
			f := newTriageAcceptanceFixture(t)
			outcome, status, verdict, state, sends := "ready", "completed", "reproduced", contract.AttemptCompleted, int64(9)
			switch mode {
			case "not_reproduced":
				verdict = "not_reproduced"
				f.transport = func(request *http.Request) (*http.Response, error) {
					return attemptE2EResponse(request, http.StatusOK), nil
				}
			case "inconclusive":
				outcome, status, verdict, state = "partial", "partial", "inconclusive", contract.AttemptCompleted
				f.transport = func(request *http.Request) (*http.Response, error) {
					return attemptE2EResponse(request, http.StatusInternalServerError), nil
				}
			case "missing_artifact":
				outcome, status, verdict, state, sends = "partial", "partial", "unknown", contract.AttemptFailed, 0
			case "missing_attempt_ref", "invented_attempt_ref":
				status = "failed"
			}
			var first, terminal triageAttemptToolObservation
			var rejected contract.RoleResult
			expectedCalls := int32(8)
			if status == "failed" {
				expectedCalls = 10
			}
			planner, calls := triageAcceptancePlanner(t, f, func(w http.ResponseWriter, r *http.Request, call int32, raw []byte) {
				// Repeat only the invalid candidate, never the accepted HTTP work.
				if status == "failed" && (call == 7 || call == 8) {
					triageAcceptanceReply(t, w, call, "finish", rejected)
					return
				}
				logicalCall := call
				if status == "failed" && call >= 9 {
					logicalCall -= 2
				}
				name := "finish"
				var args any
				switch logicalCall {
				case 1:
					name, args = "delegate_role", map[string]any{"plan_version": 1, "step_id": f.step}
				case 2:
					var request struct {
						Tools []struct {
							Function struct {
								Name string `json:"name"`
							} `json:"function"`
						} `json:"tools"`
					}
					if err := json.Unmarshal(raw, &request); err != nil {
						t.Error(err)
					}
					advertised := map[string]bool{}
					for _, tool := range request.Tools {
						advertised[tool.Function.Name] = true
					}
					for _, name := range append(policy.ToolNames("triage"), "finish") {
						if !advertised[name] {
							t.Errorf("missing active Triage tool %s", name)
						}
						delete(advertised, name)
					}
					if len(advertised) != 0 {
						t.Error("unexpected role tools", advertised)
					}
					if mode == "missing_artifact" {
						if err := os.Remove(f.artifactPath); err != nil {
							t.Error(err)
						}
					}
					name, args = "reproduce_finding", map[string]any{"finding_ref": f.finding, "run_ref": f.run, "runs": 3}
				case 3:
					first = triageAcceptanceObservation(t, raw)
					name, args = "wait_reproduction_attempt", map[string]any{"attempt_ref": first.AttemptRef, "wait_ms": 5000}
				case 4:
					terminal = triageAcceptanceObservation(t, raw)
					if terminal.AttemptRef != first.AttemptRef || terminal.State != state || terminal.Result.Verdict != verdict || terminal.EvidenceRef != f.evidence || terminal.RunRef != f.run {
						t.Error("model did not receive exact terminal facts", first, terminal)
					}
					name, args = "reproduce_finding", map[string]any{"finding_ref": f.finding, "run_ref": f.run, "runs": 3}
				case 5:
					if again := triageAcceptanceObservation(t, raw); !reflect.DeepEqual(again, terminal) {
						t.Error("repeat changed factual observation", again, terminal)
					}
					name, args = "get_reproduction_attempt", map[string]any{"attempt_ref": first.AttemptRef}
				case 6:
					if again := triageAcceptanceObservation(t, raw); !reflect.DeepEqual(again, terminal) {
						t.Error("get changed factual observation", again, terminal)
					}
					refs := []string{first.AttemptRef}
					if mode == "missing_attempt_ref" {
						refs = []string{}
					}
					if mode == "invented_attempt_ref" {
						refs = []string{f.finding}
					}
					result := triageAcceptanceResult(t, f, outcome, refs)
					rejected = result
					args = result
				case 7:
					name, args = "get_step_result", map[string]string{"step_id": f.step}
				case 8:
					if !strings.Contains(string(raw), `\"status\":\"`+status+`\"`) {
						t.Error("Planner did not receive durable role status", status)
					}
					args = map[string]string{"answer": "Triage outcome observed; task remains running."}
				default:
					t.Error("unexpected inference", call)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				triageAcceptanceReply(t, w, call, name, args)
			})
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			request := autopilot.PlannerRequest{TaskID: f.task, Key: "active-triage-acceptance"}
			result, err := planner.Run(ctx, request)
			if err != nil || result.Status != "completed" || result.Failure != nil || calls.Load() != expectedCalls {
				t.Fatal("native Triage chain failed", result, calls.Load(), err)
			}
			d := triageAcceptanceDelegation(t, f)
			if d.Status != status || d.CleanupPending || d.Execution == nil || d.Execution.ClaimID == "" {
				t.Fatal("wrong durable role completion", d)
			}
			if status == "failed" {
				if d.Result != nil || d.Failure == nil || d.Failure.Code != "INVALID_ROLE_RESULT" {
					t.Fatal("untrusted result was published", d)
				}
			} else if d.Result == nil || d.Result.Outcome != outcome || d.Failure != nil {
				t.Fatal("valid factual role result was lost", d)
			}
			records := triageAcceptanceRecords(t, f)
			if len(records) != 1 {
				t.Fatal("duplicate or missing attempt", records)
			}
			record := records[0]
			if record.ID != first.AttemptRef || record.State != state || record.Result.Verdict != verdict || record.Owner.TaskID != f.task || record.Owner.DelegationID != d.ID || record.Owner.StepID != f.step || record.Owner.PlanVersion != 1 || record.ClaimID == "" || record.Source.FindingID != f.finding || record.Source.EvidenceID != f.evidence || record.Source.ArtifactRunID != f.originalRun || record.Source.OccurrenceRunID != f.run || record.Source.ArtifactRunID == record.Source.OccurrenceRunID {
				t.Fatal("attempt lost ownership/provenance/facts", record)
			}
			if mode == "reproduced" && (record.Result.CompletedRuns != 3 || record.Result.MatchedRuns != 3 || record.Result.HealthyControls != 6) {
				t.Fatal("completed detector measurements were lost", record.Result)
			}
			if mode == "missing_artifact" && record.Result.ErrorCode != "INPUTS_UNAVAILABLE" {
				t.Fatal("missing input became another outcome", record.Result)
			}
			if mode == "inconclusive" && record.Result.DetectorReason == "" {
				t.Fatal("inconclusive detector reason was lost")
			}
			triageAcceptanceAccounting(t, f, calls.Load(), sends)
			before := triageAcceptanceRecords(t, f)
			again, err := planner.Run(ctx, request)
			if err != nil || !reflect.DeepEqual(result, again) || calls.Load() != expectedCalls || f.sends.Load() != sends || !reflect.DeepEqual(before, triageAcceptanceRecords(t, f)) {
				t.Fatal("duplicate Planner observation restarted work", again, calls.Load(), f.sends.Load(), err)
			}
			view, err := f.service.Get(ctx, f.task)
			if err != nil || view.Document.Task.State != contract.Running || view.Document.Steps[f.step].Status != status {
				t.Fatal("role finish incorrectly finalized task", err)
			}
		})
	}
}

func TestLiveAutopilotTriageSharedTargetBudgetHaltsWholeRole(t *testing.T) {
	f := newTriageAcceptanceFixture(t)
	view, err := f.service.Get(context.Background(), f.task)
	if err != nil {
		t.Fatal(err)
	}
	limits := view.Document.Task.Limits
	limits.TargetAttempts = 2
	if _, err := f.service.ApproveConstraints(context.Background(), autopilot.ApproveConstraintsRequest{Command: f.command(t, "acceptance-target-budget"), ConstraintsRef: f.constraints, Limits: limits}); err != nil {
		t.Fatal(err)
	}
	// Let the child actually enter its next inference before the target cap is
	// exhausted. Budget retirement must cancel both paths, without another call.
	allowTarget := make(chan struct{})
	release := sync.OnceFunc(func() { close(allowTarget) })
	defer release()
	respond := f.transport
	f.transport = func(request *http.Request) (*http.Response, error) {
		select {
		case <-allowTarget:
			return respond(request)
		case <-request.Context().Done():
			return nil, request.Context().Err()
		}
	}
	planner, calls := triageAcceptancePlanner(t, f, func(w http.ResponseWriter, r *http.Request, call int32, raw []byte) {
		switch call {
		case 1:
			triageAcceptanceReply(t, w, call, "delegate_role", map[string]any{"plan_version": 1, "step_id": f.step})
		case 2:
			triageAcceptanceReply(t, w, call, "reproduce_finding", map[string]any{"finding_ref": f.finding, "run_ref": f.run, "runs": 3})
		case 3:
			observation := triageAcceptanceObservation(t, raw)
			triageAcceptanceReply(t, w, call, "wait_reproduction_attempt", map[string]any{"attempt_ref": observation.AttemptRef, "wait_ms": 5000})
			release()
		default:
			t.Error("budget exhaustion allowed another model call")
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	request := autopilot.PlannerRequest{TaskID: f.task, Key: "triage-target-budget"}
	result, err := planner.Run(ctx, request)
	if err != nil || result.Status != "interrupted" || calls.Load() != 3 {
		t.Fatal("budget exhaustion did not halt the accepted interaction", result, calls.Load(), err)
	}
	d := triageLifecycleDelegation(t, f, true)
	if d.Status == "completed" || d.Result != nil || d.CleanupPending {
		t.Fatal("budget halt was published as a successful role", d)
	}
	records := triageAcceptanceRecords(t, f)
	if len(records) != 1 || records[0].State != contract.AttemptFailed || records[0].Result.Verdict != "unknown" || records[0].Result.ErrorCode != "BUDGET_EXHAUSTED" || records[0].Result.CompletedRuns != 0 || len(records[0].Result.Samples) != 0 {
		t.Fatal("target cap lost the factual failure or invented a negative verdict", records)
	}
	triageAcceptanceAccounting(t, f, calls.Load(), 2)
	budget, err := f.store.GetBudget(ctx, f.task)
	if err != nil || !budget.Exhausted {
		t.Fatal("shared budget halt was not durable", budget, err)
	}
	if _, err := planner.Run(ctx, request); err != nil || calls.Load() != 3 || f.sends.Load() != 2 {
		t.Fatal("duplicate budget-halted interaction repeated work", calls.Load(), f.sends.Load(), err)
	}
}
