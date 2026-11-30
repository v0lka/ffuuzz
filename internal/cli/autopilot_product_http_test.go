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
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
	"ffuuzz/internal/controlapi"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"github.com/google/uuid"
	"github.com/lib/pq"
)

// This product slice sends finite traffic only to a constant-200 local fixture.
// REST, database ownership, native SDK, engine and report publication are real.
func TestLiveBuiltProductAutopilotHTTPZeroFindings(t *testing.T) {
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
	const body = `{"status":"ok"}`
	const secret = "AUTOPILOT_HTTP_PRODUCT_PRIVATE_CANARY"
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		hits.Add(1)
		if request.Method != "GET" || request.URL.Path != "/status" {
			t.Error("HTTP execution left its explicit local scope", request.Method, request.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(target.Close)
	modelServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		raw, err := io.ReadAll(io.LimitReader(request.Body, (1<<20)+1))
		if err != nil || len(raw) > 1<<20 {
			t.Error("invalid native HTTP model request", err)
			w.WriteHeader(400)
			return
		}
		for _, private := range []string{secret, dir, "claim_id", "request_key"} {
			if strings.Contains(string(raw), private) {
				t.Errorf("private HTTP authority reached model: %s", private)
			}
		}
		name, args, err := autopilotProductHTTPDecision(raw)
		if err != nil {
			t.Error("scripted HTTP model could not interpret host observation:", err)
			w.WriteHeader(400)
			return
		}
		call := modelCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		encoded, _ := json.Marshal(args)
		if err := json.NewEncoder(w).Encode(map[string]any{"model": "autopilot-product-http", "choices": []any{map[string]any{"finish_reason": "tool_calls", "message": map[string]any{"role": "assistant", "content": "", "tool_calls": []any{map[string]any{"id": fmt.Sprintf("product-http-%d", call), "type": "function", "function": map[string]any{"name": name, "arguments": string(encoded)}}}}}}, "usage": map[string]int{"prompt_tokens": 100, "completion_tokens": 30}}); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(modelServer.Close)
	profiles := autopilotControlledHTTPProfile(t, "product-http", "autopilot-product-http", modelServer.URL+"/v1")
	env := []string{"FFUUZZ_AUTOPILOT_ENABLED=true", "FFUUZZ_LLM_BACKENDS=" + string(profiles)}
	seedID, taskID := uuid.NewString(), ""
	t.Cleanup(func() { cleanupAutopilotHTTPProduct(t, database, taskID, seedID) })
	p := startProduct(t, binary, dsn, dir, env...)
	u, _ := url.Parse(target.URL)
	port, _ := strconv.Atoi(u.Port())
	seed := model.RecordingSession{ID: seedID, Kind: model.RecordingIndependent, SchemaVersion: 1, CreatedAt: time.Now().UTC(), Target: model.TargetInfo{Scheme: "http", Host: "127.0.0.1", Port: port, Path: "/status"}, Entries: []model.Exchange{{RequestID: uuid.NewString(), StartedAt: time.Now().UTC(), DurationMs: 1, Request: model.RequestData{Method: "GET", Path: "/status", Query: "q=seed", Headers: map[string][]string{"X-Private-Fixture": {secret}}}, Response: model.ResponseData{Status: 200, Headers: map[string][]string{"Content-Type": {"application/json"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte(body))}}}}
	var imported operations.ImportResult
	p.mustRequest(t, "POST", "/api/v1/recordings/import", map[string]any{"sessions": []model.RecordingSession{seed}}, 201, &imported)
	if imported.Imported != 1 || imported.Failed != 0 {
		t.Fatal("HTTP fixture import failed", imported)
	}
	limits := contract.DefaultLimits()
	limits.TargetAttempts, limits.Concurrency = 16, 1
	created := autopilotProductCommand(t, p, "/api/v1/autopilot/tasks", contract.AutopilotCreateRequest{Goal: "Inspect the selected local HTTP operation, execute one finite existing-engine check, assess its exact run and report all findings including zero.", BackendID: "product-http", Limits: limits}, uuid.NewString(), 201)
	taskID = created.Receipt.TaskID
	base := "/api/v1/autopilot/tasks/" + taskID
	snapshot := autopilotProductSnapshot(t, p, base)
	configure := contract.AutopilotConfigureRequest{ExpectedRevision: snapshot.Task.Revision, RecordingIDs: []string{seedID}, Scope: contract.AutopilotScope{Targets: []contract.AutopilotTarget{{Origin: target.URL, AllowPaths: []string{"/status"}, ExcludePaths: []string{}, Methods: []string{"GET"}}}, Credentials: []contract.AutopilotCredential{}, Redirects: "none", AllowFuzzing: true, AllowReproduction: false}}
	_ = autopilotProductCommand(t, p, base+"/configure", configure, uuid.NewString(), 202)
	_ = autopilotProductCommand(t, p, base+"/plan", nil, uuid.NewString(), 202)
	productEventually(t, func() bool {
		snapshot = autopilotProductSnapshot(t, p, base)
		return snapshot.Task.State == contract.Ready && !autopilotProductTurnActive(snapshot)
	})
	if len(snapshot.Steps) != 3 || len(snapshot.Delegations) != 0 || hits.Load() != 0 || snapshot.Task.Usage.TargetAttempts != 0 {
		t.Fatal("HTTP planning dispatched target work or lost required roles", snapshot, hits.Load())
	}
	start := contract.AutopilotStartRequest{ExpectedRevision: snapshot.Task.Revision, PlanVersion: snapshot.Task.PlanVersion, ConstraintsRef: snapshot.Task.ConstraintsRef}
	startKey := uuid.NewString()
	started := autopilotProductCommand(t, p, base+"/start", start, startKey, 202)
	if again := autopilotProductCommand(t, p, base+"/start", start, startKey, 202); !reflect.DeepEqual(again, started) {
		t.Fatal("HTTP Start retry changed its receipt")
	}
	productEventually(t, func() bool { snapshot = autopilotProductSnapshot(t, p, base); return snapshot.Task.State.Terminal() })
	if snapshot.Task.State != contract.Completed || snapshot.Task.ReportRef == "" || len(snapshot.Delegations) != 4 || len(snapshot.AttemptRefs) != 0 {
		autopilotLiveLogSnapshot(t, snapshot)
		t.Fatalf("HTTP product flow did not complete: %+v", snapshot)
	}
	rolesSeen := map[string]bool{}
	for _, delegation := range snapshot.Delegations {
		if delegation.Status != "completed" || delegation.Result == nil || delegation.Failure != nil || delegation.CleanupPending {
			t.Fatal("HTTP role did not settle a validated result", delegation)
		}
		for _, step := range snapshot.Steps {
			if step.ID == delegation.StepID {
				rolesSeen[step.Role] = true
			}
		}
	}
	if !rolesSeen["recon"] || !rolesSeen["fuzzer"] || !rolesSeen["triage"] || !rolesSeen["reporter"] {
		t.Fatal("HTTP execution omitted a required role", rolesSeen)
	}
	var run contract.ReportRun
	for _, resource := range snapshot.Resources {
		if resource.Status != "terminal" {
			t.Fatal("HTTP resource remained unresolved", resource)
		}
		if resource.Kind == "run" {
			if run.RunRef != "" {
				t.Fatal("duplicate owned HTTP runs")
			}
			run.CampaignRef, run.RunRef = resource.ResourceID, resource.RunID
		}
	}
	if run.RunRef == "" || run.CampaignRef == "" {
		t.Fatal("HTTP run ownership was not retained")
	}
	var campaign controlapi.CampaignView
	p.mustRequest(t, "GET", "/api/v1/campaigns/"+run.CampaignRef, nil, 200, &campaign)
	if campaign.Status != model.CampaignFinished || campaign.ActiveRunID != run.RunRef {
		t.Fatal("HTTP campaign read did not identify the exact finished run", campaign)
	}
	var stats model.CampaignStats
	p.mustRequest(t, "GET", "/api/v1/campaigns/"+run.CampaignRef+"/stats", nil, 200, &stats)
	// The engine may skip a generated mutation. The finite task count and
	// physical target accounting remain distinct from completed primary tests.
	if stats.RunID != run.RunRef || !stats.Execution.Available || stats.Execution.TasksGenerated != 1 || stats.Execution.TasksAttempted != 1 || stats.Execution.TasksFailed != 0 || stats.TestsTotal < 0 || stats.TestsTotal > 1 {
		t.Fatal("HTTP run did not retain its finite engine statistics", stats)
	}
	var fuzzer roles.FuzzerData
	for _, delegation := range snapshot.Delegations {
		for _, step := range snapshot.Steps {
			if step.ID == delegation.StepID && step.Role == "fuzzer" {
				if err := json.Unmarshal(delegation.Result.Data, &fuzzer); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	if len(fuzzer.RunRefs) != 1 || fuzzer.RunRefs[0] != run.RunRef || len(fuzzer.CampaignRefs) != 1 || fuzzer.CampaignRefs[0] != run.CampaignRef || len(fuzzer.FindingRefs) != 0 || fuzzer.PendingObservation {
		t.Fatal("Fuzzer result changed exact run provenance", fuzzer)
	}
	var report contract.TaskReport
	reportPath := base + "/reports/" + snapshot.Task.ReportRef
	reportResponse := p.mustRequest(t, "GET", reportPath, nil, 200, &report)
	if report.Fallback || !report.CompletionEligible || !report.ManifestComplete || report.ReportingStatus != "completed" || report.Accounting.TargetAttempts != hits.Load() || hits.Load() < 1 || report.Accounting.TargetAttempts > limits.TargetAttempts || report.Accounting.ModelCalls != modelCalls.Load() || report.Accounting.ChildLaunches != 4 || report.Accounting.InputTokens != modelCalls.Load()*100 || report.Accounting.OutputTokens != modelCalls.Load()*30 {
		t.Fatal("HTTP report does not settle actual target/model activity", report, hits.Load(), modelCalls.Load())
	}
	var exported struct {
		Report contract.TaskReport   `json:"report"`
		Source contract.ReportSource `json:"source"`
	}
	p.mustRequest(t, "GET", reportPath+"/export", nil, 200, &exported)
	if len(exported.Source.Runs) != 1 || exported.Source.Runs[0].RunRef != run.RunRef || exported.Source.Runs[0].CampaignRef != run.CampaignRef || exported.Source.Runs[0].Status != "FINISHED" || !exported.Source.Runs[0].StatisticsAvailable || exported.Source.Runs[0].TestsTotal != int64(stats.TestsTotal) || exported.Source.UniqueFindings != 0 || exported.Source.RawFindings != 0 || exported.Source.FindingRunAssociations != 0 || len(exported.Source.Findings) != 0 || len(exported.Source.Attempts) != 0 || len(exported.Source.Gaps) != 0 || !exported.Source.ManifestComplete || !exported.Source.CountsExact {
		t.Fatal("zero findings hid missing run statistics or coverage", exported.Source)
	}
	var manifest struct {
		Findings []contract.ReportFinding `json:"findings"`
		Total    int                      `json:"total"`
	}
	p.mustRequest(t, "GET", reportPath+"/manifest?limit=1&offset=0", nil, 200, &manifest)
	if manifest.Findings == nil || len(manifest.Findings) != 0 || manifest.Total != 0 {
		t.Fatal("HTTP zero-findings manifest was unavailable or fabricated", manifest)
	}
	assertAutopilotHTTPProductBudget(t, database, taskID, hits.Load(), modelCalls.Load())
	for _, path := range []string{base, reportPath, reportPath + "/export"} {
		result := p.mustRequest(t, "GET", path, nil, 200, nil)
		for _, private := range []string{secret, dir, "claim_id", "request_key", "key_hash", "fingerprint"} {
			if strings.Contains(string(result.body), private) {
				t.Errorf("public HTTP result leaked %s", private)
			}
		}
	}
	autopilotProductReplay(t, p, base, snapshot)
	beforeHits, beforeCalls := hits.Load(), modelCalls.Load()
	if again := autopilotProductCommand(t, p, base+"/start", start, startKey, 202); !reflect.DeepEqual(again, started) {
		t.Fatal("terminal HTTP Start retry replaced its receipt")
	}
	p.stop(t)
	p = startProduct(t, binary, dsn, dir, env...)
	recovered := autopilotProductSnapshot(t, p, base)
	if recovered.Task.State != contract.Completed || recovered.Task.ReportRef != snapshot.Task.ReportRef || len(recovered.Delegations) != 4 || len(recovered.AttemptRefs) != 0 {
		t.Fatal("HTTP restart replaced retained ownership/results", recovered)
	}
	if retained := p.mustRequest(t, "GET", reportPath, nil, 200, nil); string(retained.body) != string(reportResponse.body) {
		t.Fatal("HTTP restart regenerated its immutable report")
	}
	_ = autopilotProductCommand(t, p, base+"/start", start, startKey, 202)
	autopilotProductReplay(t, p, base, recovered)
	if hits.Load() != beforeHits || modelCalls.Load() != beforeCalls {
		t.Fatal("HTTP restart or command recovery repeated physical work", hits.Load(), modelCalls.Load())
	}
	t.Logf("Settled local HTTP requests=%d, primary tests=%d, native model calls=%d, roles=4, findings=0; restart added no work", hits.Load(), stats.TestsTotal, modelCalls.Load())
}

func assertAutopilotHTTPProductBudget(t *testing.T, database *sql.DB, task string, hits, calls int64) {
	t.Helper()
	var targets, models, permits, attempts, runs int64
	if err := database.QueryRow(`SELECT (document->>'target_attempts')::bigint,(document->>'model_calls')::bigint FROM autopilot_budget_state WHERE task_id=$1`, task).Scan(&targets, &models); err != nil {
		t.Fatal(err)
	}
	if err := database.QueryRow(`SELECT count(*) FROM autopilot_budget_permits WHERE task_id=$1 AND document->'permit'->>'Status' IN ('reserved','unknown')`, task).Scan(&permits); err != nil {
		t.Fatal(err)
	}
	if err := database.QueryRow(`SELECT count(*) FROM autopilot_reproduction_attempts WHERE task_id=$1`, task).Scan(&attempts); err != nil {
		t.Fatal(err)
	}
	if err := database.QueryRow(`SELECT count(*) FROM autopilot_tasks t,jsonb_each(t.document->'fuzzer_steps') s WHERE t.id=$1 AND s.value->>'run_id' <> ''`, task).Scan(&runs); err != nil {
		t.Fatal(err)
	}
	if targets != hits || models != calls || permits != 0 || attempts != 0 || runs != 1 {
		t.Fatal("durable HTTP task accounting or owned work diverged", targets, hits, models, calls, permits, attempts, runs)
	}
}

func cleanupAutopilotHTTPProduct(t *testing.T, database *sql.DB, task, seed string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var campaigns []string
	var raw []byte
	if task != "" && database.QueryRowContext(ctx, "SELECT document FROM autopilot_tasks WHERE id=$1", task).Scan(&raw) == nil {
		var document contract.Document
		if err := json.Unmarshal(raw, &document); err != nil {
			t.Error(err)
		}
		for _, state := range document.FuzzerSteps {
			if state.CampaignID != "" {
				campaigns = append(campaigns, state.CampaignID)
			}
		}
	}
	if len(campaigns) > 0 {
		for _, query := range []string{"DELETE FROM operation_requests WHERE resource_id=ANY($1)", "DELETE FROM campaigns WHERE id=ANY($1)"} {
			if _, err := database.ExecContext(ctx, query, pq.Array(campaigns)); err != nil {
				t.Errorf("clean HTTP product fixture: %v", err)
			}
		}
	}
	cleanupAutopilotMetadataProduct(t, database, task, seed)
}
