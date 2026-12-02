package cli

import (
	"context"
	"database/sql"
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
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"github.com/google/uuid"
	"github.com/lib/pq"
)

// One loopback fixture remembers the first changed query. Only that exact query
// returns a synthetic 500; original/other requests are healthy. Existing engine
// mutation and confirmation create one real finding with stable replay inputs.
func TestLiveBuiltProductAutopilotHTTPManagedFinding(t *testing.T) {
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
	database, dir := productDatabase(t, dsn), t.TempDir()
	var hits, modelCalls atomic.Int64
	var targetMu sync.Mutex
	var failingQuery string
	var selected bool
	const body = `{"status":"synthetic fixture"}`
	const secret = "AUTOPILOT_FINDING_PRODUCT_PRIVATE_CANARY"
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		hits.Add(1)
		if request.Method != "GET" || request.URL.Path != "/status" {
			t.Error("managed finding execution left its local scope")
		}
		targetMu.Lock()
		if !selected && request.URL.RawQuery != "q=seed" {
			failingQuery, selected = request.URL.RawQuery, true
		}
		fail := selected && request.URL.RawQuery == failingQuery
		targetMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if fail {
			w.WriteHeader(http.StatusInternalServerError)
		}
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(target.Close)
	modelServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		raw, err := io.ReadAll(io.LimitReader(request.Body, (1<<20)+1))
		if err != nil || len(raw) > 1<<20 {
			t.Error("invalid managed finding model request", err)
			w.WriteHeader(400)
			return
		}
		for _, private := range []string{secret, dir, "claim_id", "request_key"} {
			if strings.Contains(string(raw), private) {
				t.Errorf("private managed finding authority reached model: %s", private)
			}
		}
		name, args, err := autopilotProductFindingDecision(raw)
		if err != nil {
			t.Error("managed finding model could not interpret host observation:", err)
			w.WriteHeader(400)
			return
		}
		call := modelCalls.Add(1)
		encoded, _ := json.Marshal(args)
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{"model": "autopilot-product-finding", "choices": []any{map[string]any{"finish_reason": "tool_calls", "message": map[string]any{"role": "assistant", "content": "", "tool_calls": []any{map[string]any{"id": fmt.Sprintf("product-finding-%d", call), "type": "function", "function": map[string]any{"name": name, "arguments": string(encoded)}}}}}}, "usage": map[string]int{"prompt_tokens": 100, "completion_tokens": 30}}); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(modelServer.Close)
	profiles := autopilotControlledHTTPProfile(t, "product-finding", "autopilot-product-finding", modelServer.URL+"/v1")
	env := []string{"FFUUZZ_AUTOPILOT_ENABLED=true", "FFUUZZ_LLM_BACKENDS=" + string(profiles)}
	seedID, taskID := uuid.NewString(), ""
	t.Cleanup(func() { cleanupAutopilotFindingProduct(t, database, taskID, seedID) })
	p := startProduct(t, binary, dsn, dir, env...)
	u, _ := url.Parse(target.URL)
	port, _ := strconv.Atoi(u.Port())
	seed := model.RecordingSession{ID: seedID, Kind: model.RecordingIndependent, SchemaVersion: 1, CreatedAt: time.Now().UTC(), Target: model.TargetInfo{Scheme: "http", Host: "127.0.0.1", Port: port, Path: "/status"}, Entries: []model.Exchange{{RequestID: uuid.NewString(), StartedAt: time.Now().UTC(), DurationMs: 1, Request: model.RequestData{Method: "GET", Path: "/status", Query: "q=seed", Headers: map[string][]string{"X-Private-Fixture": {secret}}}, Response: model.ResponseData{Status: 200, Headers: map[string][]string{"Content-Type": {"application/json"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte(body))}}}}
	var imported operations.ImportResult
	p.mustRequest(t, "POST", "/api/v1/recordings/import", map[string]any{"sessions": []model.RecordingSession{seed}}, 201, &imported)
	if imported.Imported != 1 || imported.Failed != 0 {
		t.Fatal("managed finding fixture import failed", imported)
	}
	limits := contract.DefaultLimits()
	limits.TargetAttempts, limits.Rate, limits.Concurrency = 256, 20, 1
	created := autopilotProductCommand(t, p, "/api/v1/autopilot/tasks", contract.AutopilotCreateRequest{Goal: "Run the bounded selected local HTTP fixture, assess and reproduce its finding under shared budgets, then preserve the complete factual report.", BackendID: "product-finding", Limits: limits}, uuid.NewString(), 201)
	taskID = created.Receipt.TaskID
	base := "/api/v1/autopilot/tasks/" + taskID
	snapshot := autopilotProductSnapshot(t, p, base)
	configure := contract.AutopilotConfigureRequest{ExpectedRevision: snapshot.Task.Revision, RecordingIDs: []string{seedID}, Scope: contract.AutopilotScope{Targets: []contract.AutopilotTarget{{Origin: target.URL, AllowPaths: []string{"/status"}, ExcludePaths: []string{}, Methods: []string{"GET"}}}, Credentials: []contract.AutopilotCredential{}, Redirects: "none", AllowFuzzing: true, AllowReproduction: true}}
	_ = autopilotProductCommand(t, p, base+"/configure", configure, uuid.NewString(), 202)
	_ = autopilotProductCommand(t, p, base+"/plan", nil, uuid.NewString(), 202)
	productEventually(t, func() bool {
		snapshot = autopilotProductSnapshot(t, p, base)
		return snapshot.Task.State == contract.Ready && !autopilotProductTurnActive(snapshot)
	})
	if hits.Load() != 0 || len(snapshot.Delegations) != 0 {
		t.Fatal("managed finding planning dispatched work")
	}
	start := contract.AutopilotStartRequest{ExpectedRevision: snapshot.Task.Revision, PlanVersion: snapshot.Task.PlanVersion, ConstraintsRef: snapshot.Task.ConstraintsRef}
	key := uuid.NewString()
	started := autopilotProductCommand(t, p, base+"/start", start, key, 202)
	if again := autopilotProductCommand(t, p, base+"/start", start, key, 202); !reflect.DeepEqual(again, started) {
		t.Fatal("managed finding Start retry changed its receipt")
	}
	productEventually(t, func() bool { snapshot = autopilotProductSnapshot(t, p, base); return snapshot.Task.State.Terminal() })
	if snapshot.Task.State != contract.Completed || snapshot.Task.ReportRef == "" || len(snapshot.Delegations) != 4 || len(snapshot.AttemptRefs) != 1 {
		autopilotLiveLogSnapshot(t, snapshot)
		t.Fatalf("managed finding flow did not complete: %+v", snapshot)
	}
	for _, delegation := range snapshot.Delegations {
		if delegation.Status != "completed" || delegation.Result == nil || delegation.Failure != nil || delegation.CleanupPending {
			t.Fatal("managed finding role result remained unresolved", delegation)
		}
	}
	var report contract.TaskReport
	reportPath := base + "/reports/" + snapshot.Task.ReportRef
	reportResponse := p.mustRequest(t, "GET", reportPath, nil, 200, &report)
	if report.Fallback || !report.CompletionEligible || !report.ManifestComplete || report.Accounting.TargetAttempts != hits.Load() || hits.Load() <= 9 || hits.Load() > limits.TargetAttempts || report.Accounting.ModelCalls != modelCalls.Load() || report.Accounting.InputTokens != modelCalls.Load()*100 || report.Accounting.OutputTokens != modelCalls.Load()*30 {
		t.Fatal("managed finding accounting did not settle physical work", report.Accounting, hits.Load(), modelCalls.Load())
	}
	var exported struct {
		Report contract.TaskReport   `json:"report"`
		Source contract.ReportSource `json:"source"`
	}
	p.mustRequest(t, "GET", reportPath+"/export", nil, 200, &exported)
	source := exported.Source
	if len(source.Findings) != 1 || source.UniqueFindings != 1 || source.FindingRunAssociations != 1 || source.RawFindings < 1 || len(source.Runs) != 1 || !source.Runs[0].StatisticsAvailable || source.Runs[0].Status != "FINISHED" || len(source.Attempts) != 1 || len(source.Gaps) != 0 || !source.ManifestComplete || !source.CountsExact {
		t.Fatal("managed finding report lost full provenance", source)
	}
	finding, run, capturedAttempt := source.Findings[0], source.Runs[0], source.Attempts[0]
	if len(finding.RunRefs) != 1 || finding.RunRefs[0] != run.RunRef || finding.EvidenceState != "ready" || finding.EvidenceRef == "" || capturedAttempt.Ref != snapshot.AttemptRefs[0] || capturedAttempt.FindingRef != finding.FindingRef || capturedAttempt.RunRef != run.RunRef || capturedAttempt.State != contract.AttemptCompleted || capturedAttempt.Result.Verdict != "reproduced" || capturedAttempt.Result.Runs != 3 || capturedAttempt.Result.CompletedRuns != 3 || capturedAttempt.Result.MatchedRuns != 3 || capturedAttempt.Result.HealthyControls != 6 {
		t.Fatal("managed finding attempt changed its immutable source or measurements", capturedAttempt, finding)
	}
	if len(report.PriorityFindingIDs) != 1 || report.PriorityFindingIDs[0] != finding.FindingRef {
		t.Fatal("Reporter priority omitted its single captured finding")
	}
	var attempt contract.ReportAttempt
	attemptPath := base + "/attempts/" + capturedAttempt.Ref
	attemptResponse := p.mustRequest(t, "GET", attemptPath, nil, 200, &attempt)
	if !reflect.DeepEqual(attempt, capturedAttempt) {
		t.Fatal("public managed attempt differs from report snapshot", attempt, capturedAttempt)
	}
	var manifest struct {
		Findings []contract.ReportFinding `json:"findings"`
		Total    int                      `json:"total"`
	}
	p.mustRequest(t, "GET", reportPath+"/manifest?limit=1&offset=0", nil, 200, &manifest)
	if !autopilotHTTPFixtureManifestMatches(manifest.Findings, manifest.Total, source.Findings) {
		t.Fatal("managed finding disappeared from the complete manifest", manifest)
	}
	assertAutopilotFindingProductBudget(t, database, taskID, hits.Load(), modelCalls.Load(), capturedAttempt.Ref)
	for _, path := range []string{base, reportPath, reportPath + "/export", attemptPath} {
		result := p.mustRequest(t, "GET", path, nil, 200, nil)
		for _, private := range []string{secret, dir, "claim_id", "request_key", "key_hash", "fingerprint"} {
			if strings.Contains(string(result.body), private) {
				t.Errorf("managed finding public result leaked %s", private)
			}
		}
	}
	beforeHits, beforeCalls := hits.Load(), modelCalls.Load()
	p.stop(t)
	p = startProduct(t, binary, dsn, dir, env...)
	recovered := autopilotProductSnapshot(t, p, base)
	if recovered.Task.State != contract.Completed || recovered.Task.ReportRef != snapshot.Task.ReportRef || len(recovered.AttemptRefs) != 1 || recovered.AttemptRefs[0] != capturedAttempt.Ref {
		t.Fatal("restart replaced completed managed finding work", recovered)
	}
	if retained := p.mustRequest(t, "GET", reportPath, nil, 200, nil); string(retained.body) != string(reportResponse.body) {
		t.Fatal("restart regenerated managed finding report")
	}
	if retained := p.mustRequest(t, "GET", attemptPath, nil, 200, nil); string(retained.body) != string(attemptResponse.body) {
		t.Fatal("restart rewrote managed attempt history")
	}
	if again := autopilotProductCommand(t, p, base+"/start", start, key, 202); !reflect.DeepEqual(again, started) {
		t.Fatal("restart lost managed finding Start receipt")
	}
	autopilotProductReplay(t, p, base, recovered)
	if hits.Load() != beforeHits || modelCalls.Load() != beforeCalls {
		t.Fatal("restart repeated managed finding effects", hits.Load(), modelCalls.Load())
	}
	t.Logf("Managed finding retained 3/3 matches,6 healthy controls; settled HTTP=%d modelcalls=%d; duplicate attempt/Start and restart added no work", hits.Load(), modelCalls.Load())
}

func assertAutopilotFindingProductBudget(t *testing.T, database *sql.DB, task string, hits, calls int64, attempt string) {
	t.Helper()
	var targets, models, permits, attempts int64
	if err := database.QueryRow(`SELECT (document->>'target_attempts')::bigint,(document->>'model_calls')::bigint FROM autopilot_budget_state WHERE task_id=$1`, task).Scan(&targets, &models); err != nil {
		t.Fatal(err)
	}
	if err := database.QueryRow(`SELECT count(*) FROM autopilot_budget_permits WHERE task_id=$1 AND document->'permit'->>'Status' IN ('reserved','unknown')`, task).Scan(&permits); err != nil {
		t.Fatal(err)
	}
	if err := database.QueryRow(`SELECT count(*) FROM autopilot_reproduction_attempts WHERE task_id=$1 AND id=$2 AND state='completed'`, task, attempt).Scan(&attempts); err != nil {
		t.Fatal(err)
	}
	if targets != hits || models != calls || permits != 0 || attempts != 1 {
		t.Fatal("managed finding SQL accounting or ownership diverged", targets, hits, models, calls, permits, attempts)
	}
}

func cleanupAutopilotFindingProduct(t *testing.T, database *sql.DB, task, seed string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var raw []byte
	if task != "" && database.QueryRowContext(ctx, "SELECT document FROM autopilot_tasks WHERE id=$1", task).Scan(&raw) == nil {
		var document contract.Document
		if err := json.Unmarshal(raw, &document); err != nil {
			t.Error(err)
		}
		var campaigns []string
		for _, step := range document.FuzzerSteps {
			if step.CampaignID != "" {
				campaigns = append(campaigns, step.CampaignID)
			}
		}
		if len(campaigns) > 0 {
			if _, err := database.ExecContext(ctx, "DELETE FROM findings WHERE campaign_id=ANY($1)", pq.Array(campaigns)); err != nil {
				t.Error("clean managed findings", err)
			}
		}
	}
	cleanupAutopilotHTTPProduct(t, database, task, seed)
}
