package cli

import (
	"bufio"
	"context"
	"database/sql"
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
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"github.com/google/uuid"
)

// The first product slice is read-only. The finished executable owns REST,
// PostgreSQL, native sp4rk, Recon, Reporter and factual finalization. Its only
// synthetic boundary is the model; a target listener proves no HTTP is sent.
func TestLiveBuiltProductAutopilotSavedMetadata(t *testing.T) {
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
	database := productDatabase(t, dsn)
	dir := t.TempDir()
	var hits, modelCalls atomic.Int64
	const secret = "AUTOPILOT_PRODUCT_PRIVATE_CANARY"
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = io.WriteString(w, `{"status":"ok"}`)
	}))
	t.Cleanup(target.Close)
	modelServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(io.LimitReader(r.Body, (1<<20)+1))
		if err != nil || len(raw) > 1<<20 {
			t.Error("invalid model request", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		for _, private := range []string{secret, dir, "claim_id", "request_key"} {
			if strings.Contains(string(raw), private) {
				t.Errorf("private execution authority reached model: %s", private)
			}
		}
		name, args, err := autopilotProductMetadataDecision(raw)
		if err != nil {
			t.Error("scripted model could not interpret tool observations:", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		call := modelCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		encoded, _ := json.Marshal(args)
		if err := json.NewEncoder(w).Encode(map[string]any{"model": "autopilot-product", "choices": []any{map[string]any{"finish_reason": "tool_calls", "message": map[string]any{"role": "assistant", "content": "", "tool_calls": []any{map[string]any{"id": fmt.Sprintf("product-%d", call), "type": "function", "function": map[string]any{"name": name, "arguments": string(encoded)}}}}}}, "usage": map[string]int{"prompt_tokens": 100, "completion_tokens": 30}}); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(modelServer.Close)
	profiles, _ := json.Marshal([]map[string]any{{"id": "product", "enabled": true, "provider": "openai", "model": "autopilot-product", "base_url": modelServer.URL + "/v1", "max_tokens": 2048, "timeout": "15s"}})
	env := []string{"FFUUZZ_LLM_BACKENDS=" + string(profiles)}
	seedID, taskID := uuid.NewString(), ""
	t.Cleanup(func() { cleanupAutopilotMetadataProduct(t, database, taskID, seedID) })
	p := startProduct(t, binary, dsn, dir, env...)
	targetURL, _ := url.Parse(target.URL)
	port, _ := strconv.Atoi(targetURL.Port())
	seed := model.RecordingSession{ID: seedID, Kind: model.RecordingIndependent, SchemaVersion: 1, CreatedAt: time.Now().UTC(), Target: model.TargetInfo{Scheme: "http", Host: "127.0.0.1", Port: port, Path: "/status"}, Entries: []model.Exchange{{RequestID: uuid.NewString(), StartedAt: time.Now().UTC(), DurationMs: 1, Request: model.RequestData{Method: "GET", Path: "/status", Headers: map[string][]string{"X-Private-Fixture": {secret}}}, Response: model.ResponseData{Status: 200, Headers: map[string][]string{"Content-Type": {"application/json"}}}}}}
	var imported operations.ImportResult
	p.mustRequest(t, http.MethodPost, "/api/v1/recordings/import", map[string]any{"sessions": []model.RecordingSession{seed}}, http.StatusCreated, &imported)
	if imported.Imported != 1 || imported.Failed != 0 {
		t.Fatal("fixture import failed", imported)
	}
	create := contract.AutopilotCreateRequest{Goal: "Inspect the saved HTTP metadata and report its coverage without sending target requests.", BackendID: "product", Limits: contract.DefaultLimits(), PlanningMode: contract.PlanningModeSavedAnalysis}
	createKey := uuid.NewString()
	created := autopilotProductCommand(t, p, "/api/v1/autopilot/tasks", create, createKey, http.StatusCreated)
	if created.Receipt == nil || created.Receipt.TaskID == "" {
		t.Fatal("create did not return a durable task identity", created)
	}
	taskID = created.Receipt.TaskID
	base := "/api/v1/autopilot/tasks/" + taskID
	if again := autopilotProductCommand(t, p, "/api/v1/autopilot/tasks", create, createKey, http.StatusCreated); !reflect.DeepEqual(created, again) {
		t.Fatal("create retry changed its receipt", again)
	}
	snapshot := autopilotProductSnapshot(t, p, base)
	if snapshot.Task.PlanningMode != contract.PlanningModeSavedAnalysis {
		t.Fatal("saved analysis intent was not retained by product", snapshot.Task.PlanningMode)
	}
	configure := contract.AutopilotConfigureRequest{ExpectedRevision: snapshot.Task.Revision, RecordingIDs: []string{seedID}, Scope: contract.AutopilotScope{Targets: []contract.AutopilotTarget{{Origin: target.URL, AllowPaths: []string{"/status"}, ExcludePaths: []string{}, Methods: []string{"GET"}}}, Credentials: []contract.AutopilotCredential{}, Redirects: "none", AllowFuzzing: false, AllowReproduction: false}}
	configureKey := uuid.NewString()
	configured := autopilotProductCommand(t, p, base+"/configure", configure, configureKey, http.StatusAccepted)
	if again := autopilotProductCommand(t, p, base+"/configure", configure, configureKey, http.StatusAccepted); !reflect.DeepEqual(configured, again) {
		t.Fatal("configure retry recaptured input or changed its receipt", again)
	}
	planKey := uuid.NewString()
	planned := autopilotProductCommand(t, p, base+"/plan", nil, planKey, http.StatusAccepted)
	productEventually(t, func() bool {
		snapshot = autopilotProductSnapshot(t, p, base)
		return snapshot.Task.State == contract.Ready && !autopilotProductTurnActive(snapshot)
	})
	if len(snapshot.Plans) != 1 || len(snapshot.Steps) != 1 || snapshot.Steps[0].Role != "recon" || len(snapshot.Delegations) != 0 || hits.Load() != 0 || snapshot.Task.Usage.TargetAttempts != 0 {
		t.Fatal("planning launched work or did not retain its displayed Recon plan", snapshot, hits.Load())
	}
	if again := autopilotProductCommand(t, p, base+"/plan", nil, planKey, http.StatusAccepted); again.Turn == nil || planned.Turn == nil || again.Turn.ID != planned.Turn.ID {
		t.Fatal("Plan retry created another model interaction", again)
	}
	preStartCalls := modelCalls.Load()
	for range 3 {
		_ = autopilotProductSnapshot(t, p, base)
	}
	if modelCalls.Load() != preStartCalls || hits.Load() != 0 {
		t.Fatal("observation dispatched model or target work")
	}
	start := contract.AutopilotStartRequest{ExpectedRevision: snapshot.Task.Revision, PlanVersion: snapshot.Task.PlanVersion, ConstraintsRef: snapshot.Task.ConstraintsRef}
	startKey := uuid.NewString()
	started := autopilotProductCommand(t, p, base+"/start", start, startKey, http.StatusAccepted)
	if again := autopilotProductCommand(t, p, base+"/start", start, startKey, http.StatusAccepted); !reflect.DeepEqual(started, again) {
		t.Fatal("Start retry accepted another execution", again)
	}
	productEventually(t, func() bool {
		snapshot = autopilotProductSnapshot(t, p, base)
		return snapshot.Task.State.Terminal()
	})
	if snapshot.Task.State != contract.Completed || snapshot.Task.ReportRef == "" || len(snapshot.Delegations) != 2 || len(snapshot.Resources) != 0 || len(snapshot.AttemptRefs) != 0 {
		t.Fatalf("public read-only product flow did not complete: %+v", snapshot)
	}
	for _, d := range snapshot.Delegations {
		if d.Status != "completed" || d.Result == nil || d.Failure != nil || d.CleanupPending {
			t.Fatal("role finish was not host-validated and committed", d)
		}
	}
	var report contract.TaskReport
	reportPath := base + "/reports/" + snapshot.Task.ReportRef
	reportResponse := p.mustRequest(t, http.MethodGet, reportPath, nil, http.StatusOK, &report)
	if report.Fallback || !report.CompletionEligible || !report.ManifestComplete || report.ReportingStatus != "completed" || report.Accounting.ModelCalls != modelCalls.Load() || report.Accounting.TargetAttempts != 0 || hits.Load() != 0 || report.Accounting.ChildLaunches != 2 || report.Accounting.ModelCalls <= preStartCalls {
		t.Fatal("report does not reflect the completed read-only execution", report, modelCalls.Load(), hits.Load())
	}
	if report.Accounting.InputTokens != modelCalls.Load()*100 || report.Accounting.OutputTokens != modelCalls.Load()*30 {
		t.Fatal("actual model usage was not settled", report.Accounting)
	}
	var manifest struct {
		Findings []contract.ReportFinding `json:"findings"`
		Total    int                      `json:"total"`
	}
	p.mustRequest(t, http.MethodGet, reportPath+"/manifest?limit=1&offset=0", nil, http.StatusOK, &manifest)
	if manifest.Total != 0 || len(manifest.Findings) != 0 {
		t.Fatal("saved metadata inspection invented target findings", manifest)
	}
	for _, path := range []string{base, reportPath, reportPath + "/export", reportPath + "/manifest"} {
		response := p.mustRequest(t, http.MethodGet, path, nil, http.StatusOK, nil)
		for _, private := range []string{secret, dir, "claim_id", "request_key", "key_hash", "fingerprint"} {
			if strings.Contains(string(response.body), private) {
				t.Errorf("public task result leaked %s", private)
			}
		}
	}
	assertAutopilotProductBudget(t, database, taskID, modelCalls.Load())
	autopilotProductReplay(t, p, base, snapshot)
	beforeModel := modelCalls.Load()
	if again := autopilotProductCommand(t, p, base+"/start", start, startKey, http.StatusAccepted); !reflect.DeepEqual(started, again) {
		t.Fatal("terminal Start retry lost its original receipt", again)
	}
	p.stop(t)
	p = startProduct(t, binary, dsn, dir, env...)
	recovered := autopilotProductSnapshot(t, p, base)
	if recovered.Task.State != contract.Completed || recovered.Task.ReportRef != snapshot.Task.ReportRef || len(recovered.Delegations) != 2 {
		t.Fatal("restart replaced the completed task", recovered)
	}
	if retained := p.mustRequest(t, http.MethodGet, reportPath, nil, http.StatusOK, nil); string(retained.body) != string(reportResponse.body) {
		t.Fatal("restart regenerated the immutable report")
	}
	_ = autopilotProductCommand(t, p, base+"/start", start, startKey, http.StatusAccepted)
	autopilotProductReplay(t, p, base, recovered)
	if hits.Load() != 0 || modelCalls.Load() != beforeModel {
		t.Fatal("restart/reconnect/receipt recovery repeated external effects", hits.Load(), modelCalls.Load())
	}
}

func TestLiveBuiltProductAutopilotExplicitlyDisabled(t *testing.T) {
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
	p := startProduct(t, binary, dsn, t.TempDir(), "FFUUZZ_AUTOPILOT_ENABLED=false")
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		var body any
		key := ""
		if method == http.MethodPost {
			body = contract.AutopilotCreateRequest{Goal: "Inspect saved metadata", BackendID: "default", Limits: contract.DefaultLimits()}
			key = uuid.NewString()
		}
		response, err := p.request(context.Background(), method, "/api/v1/autopilot/tasks", body, key)
		var failure struct {
			Error string `json:"error"`
		}
		if err != nil || response.status != http.StatusServiceUnavailable || json.Unmarshal(response.body, &failure) != nil || failure.Error != "AUTOPILOT_UNAVAILABLE" {
			t.Fatalf("disabled %s: status=%d error=%v body=%s", method, response.status, err, response.body)
		}
	}
	var runtime struct {
		Fields map[string]struct {
			Effective string `json:"effective"`
		} `json:"fields"`
	}
	p.mustRequest(t, http.MethodGet, "/api/v1/config/runtime", nil, http.StatusOK, &runtime)
	if runtime.Fields["autopilot_enabled"].Effective != "false" {
		t.Fatal("effective runtime does not expose disabled autopilot", runtime.Fields)
	}
	p.mustRequest(t, http.MethodGet, "/api/v1/catalog/mutations", nil, http.StatusOK, nil)
	manual, err := p.request(context.Background(), http.MethodGet, "/api/v1/campaigns", nil, "")
	if err != nil || manual.status != http.StatusOK && manual.status != http.StatusNoContent {
		t.Fatal("disabled autopilot blocked manual campaign reads", manual.status, err)
	}
}

func autopilotProductCommand(t *testing.T, p *productProcess, path string, body any, key string, status int) contract.AutopilotCommandResult {
	t.Helper()
	response, err := p.request(context.Background(), http.MethodPost, path, body, key)
	var result contract.AutopilotCommandResult
	if err != nil || response.status != status || json.Unmarshal(response.body, &result) != nil || !result.Accepted || !result.Journaled || response.header.Get("Cache-Control") != "no-store" {
		t.Fatalf("autopilot command %s: status=%d error=%v body=%s", path, response.status, err, response.body)
	}
	return result
}

// Stop's durable latch is authoritative while journal repair stays opportunistic,
// so journaled=false is a legal accepted outcome (specs/domains/autopilot.md).
// The stop receipt is not identity: the durable result is observed separately
// as the terminal task state, never through this acknowledgement.
func autopilotProductStop(t *testing.T, p *productProcess, base string) {
	t.Helper()
	response, err := p.request(context.Background(), http.MethodPost, base+"/stop", nil, uuid.NewString())
	var result contract.AutopilotCommandResult
	if err != nil || response.status != http.StatusAccepted || json.Unmarshal(response.body, &result) != nil || !result.Accepted || response.header.Get("Cache-Control") != "no-store" {
		t.Fatalf("autopilot stop command %s: status=%d error=%v body=%s", base+"/stop", response.status, err, response.body)
	}
}

func autopilotProductSnapshot(t *testing.T, p *productProcess, base string) contract.AutopilotSnapshot {
	t.Helper()
	var snapshot contract.AutopilotSnapshot
	p.mustRequest(t, http.MethodGet, base, nil, http.StatusOK, &snapshot)
	return snapshot
}

func autopilotProductTurnActive(snapshot contract.AutopilotSnapshot) bool {
	for _, turn := range snapshot.Turns {
		if turn.Status == "running" {
			return true
		}
	}
	return false
}

func autopilotProductReplay(t *testing.T, p *productProcess, base string, snapshot contract.AutopilotSnapshot) {
	t.Helper()
	for _, cursor := range []int64{snapshot.Watermark, snapshot.Watermark + 1000} {
		var observation contract.AutopilotObservation
		p.mustRequest(t, http.MethodGet, fmt.Sprintf("%s/events?after=%d", base, cursor), nil, http.StatusOK, &observation)
		if observation.Watermark != snapshot.Watermark || observation.Snapshot.Task.Revision != snapshot.Task.Revision || observation.Reset != (cursor > snapshot.Watermark) || len(observation.Events) != 0 {
			t.Fatal("event replay/reset is not one authoritative observation", observation)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, p.base+base+"/stream", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Last-Event-ID", strconv.FormatInt(snapshot.Watermark, 10))
	response, err := p.client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK || !strings.Contains(response.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatal("public SSE is unavailable", response.Status)
	}
	scanner := bufio.NewScanner(io.LimitReader(response.Body, 2<<20))
	scanner.Buffer(make([]byte, 4096), 2<<20)
	seen := false
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "data: ") {
			var observation contract.AutopilotObservation
			if json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &observation) != nil || observation.Watermark != snapshot.Watermark || observation.Snapshot.Task.State != snapshot.Task.State || observation.Reset {
				t.Fatal("SSE resume changed the terminal result")
			}
			seen = true
		}
	}
	if err := scanner.Err(); err != nil || !seen {
		t.Fatal("terminal SSE did not finish with its saved observation", err)
	}
}

func assertAutopilotProductBudget(t *testing.T, database *sql.DB, task string, modelCalls int64) {
	t.Helper()
	var targetCount, modelCount, outstanding int64
	if err := database.QueryRow(`SELECT (document->>'target_attempts')::bigint,(document->>'model_calls')::bigint FROM autopilot_budget_state WHERE task_id=$1`, task).Scan(&targetCount, &modelCount); err != nil {
		t.Fatal(err)
	}
	if err := database.QueryRow(`SELECT count(*) FROM autopilot_budget_permits WHERE task_id=$1 AND document->'permit'->>'Status' IN ('reserved','unknown')`, task).Scan(&outstanding); err != nil {
		t.Fatal(err)
	}
	if targetCount != 0 || modelCount != modelCalls || outstanding != 0 {
		t.Fatal("durable task accounting did not settle exact calls", targetCount, modelCount, outstanding)
	}
}

func cleanupAutopilotMetadataProduct(t *testing.T, database *sql.DB, task, seed string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if task != "" {
		if _, err := database.ExecContext(ctx, "DELETE FROM autopilot_tasks WHERE id=$1", task); err != nil {
			t.Errorf("clean product task: %v", err)
		}
	}
	if _, err := database.ExecContext(ctx, "DELETE FROM recordings WHERE id=$1", seed); err != nil {
		t.Errorf("clean product recording: %v", err)
	}
}
