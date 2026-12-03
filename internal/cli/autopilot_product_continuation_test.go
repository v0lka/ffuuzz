package cli

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"github.com/google/uuid"
)

// The product owns the complete question/answer/continuation path. A controlled
// native model asks once, then all four roles use the actual application ports.
func TestLiveBuiltProductAutopilotAnsweredRoleContinuation(t *testing.T) {
	dsn, binary := os.Getenv("FFUUZZ_PRODUCT_TEST_DSN"), os.Getenv("FFUUZZ_SMOKE_BINARY")
	if dsn == "" || binary == "" {
		if os.Getenv("FFUUZZ_REQUIRE_PRODUCT_TESTS") == "1" {
			t.Fatal("FFUUZZ_PRODUCT_TEST_DSN and FFUUZZ_SMOKE_BINARY are required")
		}
		t.Skip("dedicated PostgreSQL and an explicitly built FFUUZZ binary required")
	}
	if err := validateProductTestDSN(dsn); err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(binary) {
		t.Fatal("FFUUZZ_SMOKE_BINARY must be absolute")
	}
	for _, stop := range []bool{false, true} {
		name := "explicit_continue"
		if stop {
			name = "stop_before_continue"
		}
		t.Run(name, func(t *testing.T) { autopilotProductContinuationScenario(t, dsn, binary, stop) })
	}
}

func autopilotProductContinuationScenario(t *testing.T, dsn, binary string, stop bool) {
	t.Helper()
	database := productDatabase(t, dsn)
	var hits, calls atomic.Int64
	controlled := &autopilotProductContinuationModel{}
	const body = `{"status":"ok"}`
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Method != "GET" || r.URL.Path != "/status" {
			t.Error("continued HTTP work left its owned fixture scope")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(target.Close)
	modelServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(io.LimitReader(r.Body, (1<<20)+1))
		if err != nil || len(raw) > 1<<20 {
			t.Error("invalid continuation model request")
			w.WriteHeader(400)
			return
		}
		tool, args, err := controlled.decide(raw)
		if err != nil {
			t.Error("controlled continuation model rejected host observations:", err)
			w.WriteHeader(400)
			return
		}
		call := calls.Add(1)
		encoded, _ := json.Marshal(args)
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{"model": "autopilot-product-continuation", "choices": []any{map[string]any{"finish_reason": "tool_calls", "message": map[string]any{"role": "assistant", "content": "", "tool_calls": []any{map[string]any{"id": fmt.Sprintf("continuation-%d", call), "type": "function", "function": map[string]any{"name": tool, "arguments": string(encoded)}}}}}}, "usage": map[string]int{"prompt_tokens": 100, "completion_tokens": 30}}); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(modelServer.Close)
	profile := autopilotControlledHTTPProfile(t, "product-continuation", "autopilot-product-continuation", modelServer.URL+"/v1")
	seedID, taskID := uuid.NewString(), ""
	t.Cleanup(func() { cleanupAutopilotHTTPProduct(t, database, taskID, seedID) })
	p := startProduct(t, binary, dsn, t.TempDir(), "FFUUZZ_AUTOPILOT_ENABLED=true", "FFUUZZ_LLM_BACKENDS="+string(profile))
	u, _ := url.Parse(target.URL)
	port, _ := strconv.Atoi(u.Port())
	seed := model.RecordingSession{ID: seedID, Kind: model.RecordingIndependent, SchemaVersion: 1, CreatedAt: time.Now().UTC(), Target: model.TargetInfo{Scheme: "http", Host: "127.0.0.1", Port: port, Path: "/status"}, Entries: []model.Exchange{{RequestID: uuid.NewString(), StartedAt: time.Now().UTC(), DurationMs: 1, Request: model.RequestData{Method: "GET", Path: "/status", Query: "q=seed"}, Response: model.ResponseData{Status: 200, Headers: map[string][]string{"Content-Type": {"application/json"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte(body))}}}}
	var imported operations.ImportResult
	p.mustRequest(t, "POST", "/api/v1/recordings/import", map[string]any{"sessions": []model.RecordingSession{seed}}, 201, &imported)
	if imported.Imported != 1 || imported.Failed != 0 {
		t.Fatal("continuation fixture import failed", imported)
	}
	limits := contract.DefaultLimits()
	limits.TargetAttempts, limits.Concurrency = 16, 1
	created := autopilotProductCommand(t, p, "/api/v1/autopilot/tasks", contract.AutopilotCreateRequest{Goal: "Inspect the selected local HTTP fixture, ask for its confirmation if needed, execute one finite existing-engine check, assess the exact run and report all findings including zero.", BackendID: "product-continuation", Limits: limits}, uuid.NewString(), 201)
	taskID = created.Receipt.TaskID
	base := "/api/v1/autopilot/tasks/" + taskID
	snapshot := autopilotProductSnapshot(t, p, base)
	_ = autopilotProductCommand(t, p, base+"/configure", contract.AutopilotConfigureRequest{ExpectedRevision: snapshot.Task.Revision, RecordingIDs: []string{seedID}, Scope: contract.AutopilotScope{Targets: []contract.AutopilotTarget{{Origin: target.URL, AllowPaths: []string{"/status"}, ExcludePaths: []string{}, Methods: []string{"GET"}}}, Credentials: []contract.AutopilotCredential{}, Redirects: "none", AllowFuzzing: true}}, uuid.NewString(), 202)
	_ = autopilotProductCommand(t, p, base+"/plan", nil, uuid.NewString(), 202)
	productEventually(t, func() bool {
		snapshot = autopilotProductSnapshot(t, p, base)
		return snapshot.Task.State == contract.Ready && !autopilotProductTurnActive(snapshot)
	})
	if len(snapshot.Steps) != 3 || len(snapshot.Delegations) != 0 || hits.Load() != 0 {
		t.Fatal("continuation planning dispatched work or omitted required steps")
	}
	_ = autopilotProductCommand(t, p, base+"/start", contract.AutopilotStartRequest{ExpectedRevision: snapshot.Task.Revision, PlanVersion: snapshot.Task.PlanVersion, ConstraintsRef: snapshot.Task.ConstraintsRef}, uuid.NewString(), 202)
	productEventually(t, func() bool {
		snapshot = autopilotProductSnapshot(t, p, base)
		return snapshot.Task.State == contract.WaitingUser && !autopilotProductTurnActive(snapshot) && len(snapshot.Delegations) == 1 && !snapshot.Delegations[0].CleanupPending
	})
	previous := snapshot.Delegations[0]
	if previous.Status != "needs_input" || previous.Result == nil || previous.Result.Outcome != "needs_input" || len(snapshot.Messages) != 1 || snapshot.Messages[0].OriginDelegationID != previous.ID || snapshot.Messages[0].Text != autopilotContinuationQuestion || hits.Load() != 0 {
		t.Fatal("the required role question was not retained with its origin", snapshot)
	}
	previousResult, _ := json.Marshal(previous.Result)
	questionID := snapshot.Messages[0].ID
	beforeCalls := calls.Load()
	answer := contract.AutopilotAnswerRequest{ExpectedRevision: snapshot.Task.Revision, QuestionID: questionID, Text: autopilotContinuationAnswer}
	answerKey := uuid.NewString()
	answered := autopilotProductCommand(t, p, base+"/answers", answer, answerKey, 202)
	if again := autopilotProductCommand(t, p, base+"/answers", answer, answerKey, 202); !reflect.DeepEqual(again, answered) {
		t.Fatal("answer receipt retry changed the owned answer")
	}
	productEventually(t, func() bool {
		snapshot = autopilotProductSnapshot(t, p, base)
		for _, step := range snapshot.Steps {
			if step.ID == previous.StepID && step.Continuation != nil && step.Continuation.Ready {
				return true
			}
		}
		return false
	})
	// Observations and a quiet interval cannot themselves wake the answered role.
	time.Sleep(200 * time.Millisecond)
	snapshot = autopilotProductSnapshot(t, p, base)
	if snapshot.Task.State != contract.WaitingUser || autopilotProductTurnActive(snapshot) || len(snapshot.Delegations) != 1 || hits.Load() != 0 || calls.Load() != beforeCalls {
		t.Fatal("answer or observation dispatched work before explicit continuation", snapshot.Task.State, calls.Load(), beforeCalls, hits.Load())
	}
	var option *contract.AutopilotContinuationOption
	for _, step := range snapshot.Steps {
		if step.ID == previous.StepID {
			option = step.Continuation
		}
	}
	if option == nil || !option.Ready || option.AffectedSteps != 3 || option.RequiresEffectsAcknowledgement || len(option.AnswerIDs) != 1 || len(option.QuestionIDs) != 1 || option.QuestionIDs[0] != questionID {
		t.Fatal("host did not project the answered pending graph", option)
	}
	path := base + "/steps/" + previous.StepID + "/continue"
	request := contract.AutopilotContinueRequest{ExpectedRevision: snapshot.Task.Revision, DelegationID: previous.ID, AnswerIDs: option.AnswerIDs}
	if stop {
		// Stop authority is the latch plus the observed terminal state below;
		// an opportunistically unjournaled stop must not fail this acceptance.
		autopilotProductStop(t, p, base)
		productEventually(t, func() bool { snapshot = autopilotProductSnapshot(t, p, base); return snapshot.Task.State.Terminal() })
		p.mustRequest(t, "POST", path, request, 400, nil) // No request key is never authority.
		response, err := p.request(context.Background(), "POST", path, request, uuid.NewString())
		if err != nil || response.status != http.StatusConflict || snapshot.Task.State != contract.Cancelled || hits.Load() != 0 || calls.Load() != beforeCalls || controlled.continuedReconObserved.Load() {
			t.Fatal("Stop admitted an answered role continuation", response.status, err, snapshot.Task.State)
		}
		return
	}
	key := uuid.NewString()
	first := autopilotProductDropContinuationAck(t, p, path, request, key)
	continued := autopilotProductCommand(t, p, path, request, key, 202)
	if !reflect.DeepEqual(first, continued) || continued.Receipt.EntityID == previous.StepID {
		t.Fatal("unknown continuation acknowledgement replaced its receipt or step identity")
	}
	productEventually(t, func() bool { snapshot = autopilotProductSnapshot(t, p, base); return snapshot.Task.State.Terminal() })
	if snapshot.Task.State != contract.Completed || len(snapshot.Delegations) != 5 || snapshot.Task.ReportRef == "" || !controlled.continuedReconObserved.Load() {
		autopilotLiveLogSnapshot(t, snapshot)
		t.Fatal("continued product flow did not complete all four roles", snapshot.Task.State, len(snapshot.Delegations))
	}
	settled := map[string]bool{}
	for _, delegation := range snapshot.Delegations {
		if delegation.ID == previous.ID {
			retained, _ := json.Marshal(delegation.Result)
			if delegation.Status != "needs_input" || !bytes.Equal(retained, previousResult) {
				t.Fatal("continuation rewrote the immutable previous role attempt")
			}
			continue
		}
		if delegation.Status != "completed" || delegation.Result == nil || delegation.Result.Outcome != "ready" || delegation.Failure != nil || delegation.CleanupPending {
			t.Fatal("a continued role did not settle a validated ready result", delegation)
		}
		for _, step := range snapshot.Steps {
			if step.ID == delegation.StepID {
				settled[step.Role] = true
			}
		}
	}
	if !settled["recon"] || !settled["fuzzer"] || !settled["triage"] || !settled["reporter"] {
		t.Fatal("continued analysis skipped a role", settled)
	}
	var report contract.TaskReport
	p.mustRequest(t, "GET", base+"/reports/"+snapshot.Task.ReportRef, nil, 200, &report)
	if report.Fallback || !report.CompletionEligible || !report.ManifestComplete || report.Accounting.ChildLaunches != 5 || report.Accounting.ModelCalls != calls.Load() || report.Accounting.TargetAttempts != hits.Load() || hits.Load() < 1 {
		t.Fatal("continued report lost grounded shared accounting", report, calls.Load(), hits.Load())
	}
	assertAutopilotHTTPProductBudget(t, database, taskID, hits.Load(), calls.Load())
	beforeHits, completedCalls := hits.Load(), calls.Load()
	if again := autopilotProductCommand(t, p, path, request, key, 202); !reflect.DeepEqual(again, continued) {
		t.Fatal("terminal continuation retry changed its receipt")
	}
	if hits.Load() != beforeHits || calls.Load() != completedCalls {
		t.Fatal("continuation receipt replay repeated completed work")
	}
}

// The proxy lets the application commit its real receipt, then closes the
// observing connection before returning it. Retrying the same command must
// recover that receipt without cloning or dispatching the graph again.
func autopilotProductDropContinuationAck(t *testing.T, p *productProcess, path string, body contract.AutopilotContinueRequest, key string) contract.AutopilotCommandResult {
	t.Helper()
	accepted := make(chan contract.AutopilotCommandResult, 1)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		response, err := p.request(r.Context(), "POST", path, body, key)
		var result contract.AutopilotCommandResult
		if err != nil || response.status != http.StatusAccepted || json.Unmarshal(response.body, &result) != nil || !result.Accepted || result.Receipt == nil {
			t.Error("owned proxy did not observe a committed continuation receipt", response.status, err)
			w.WriteHeader(502)
			return
		}
		accepted <- result
		connection, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		_ = connection.Close()
	}))
	defer proxy.Close()
	encoded, _ := json.Marshal(body)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "POST", proxy.URL, bytes.NewReader(encoded))
	req.GetBody = nil
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", key)
	response, err := p.client.Do(req)
	if response != nil {
		_ = response.Body.Close()
	}
	if err == nil {
		t.Fatal("the proxy did not lose the observing continuation acknowledgement")
	}
	select {
	case result := <-accepted:
		return result
	default:
		t.Fatal("the lost acknowledgement did not follow a real accepted command")
		return contract.AutopilotCommandResult{}
	}
}
