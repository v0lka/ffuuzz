package cli

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/localmodel"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"github.com/google/uuid"
)

// This opt-in product test exercises real model decisions through the app-owned
// engine. Unlike the separate external-server quality probe, it does not claim
// independent wire/token measurements: it verifies host/SQL/physical HTTP facts.
func TestLiveManagedEngineHTTPWorkflow(t *testing.T) {
	if os.Getenv("FFUUZZ_LIVE_MANAGED_MODEL_TEST") != "1" {
		t.Skip("explicit managed native-model acceptance required")
	}
	for _, finding := range []bool{false, true} {
		name := "zero"
		if finding {
			name = "finding"
		}
		t.Run(name, func(t *testing.T) { managedEngineHTTPWorkflow(t, finding) })
	}
}

func managedEngineHTTPWorkflow(t *testing.T, finding bool) {
	dsn, binary, cache, weights := os.Getenv("FFUUZZ_PRODUCT_TEST_DSN"), os.Getenv("FFUUZZ_SMOKE_BINARY"), os.Getenv("FFUUZZ_MANAGED_MODEL_CACHE"), os.Getenv("FFUUZZ_MANAGED_MODEL_WEIGHTS")
	if err := validateProductTestDSN(dsn); err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(binary) || !filepath.IsAbs(cache) || !filepath.IsAbs(weights) {
		t.Fatal("explicit binary, private cache and reviewed weights paths required")
	}
	database, dir := productDatabase(t, dsn), t.TempDir()
	var hits atomic.Int64
	var mu sync.Mutex
	selected := false
	query := ""
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Method != "GET" || r.URL.Path != "/status" {
			t.Error("changed selected method/path")
			w.WriteHeader(403)
			return
		}
		mu.Lock()
		if finding && !selected && r.URL.RawQuery != "q=seed" {
			query = r.URL.RawQuery
			selected = true
		}
		fail := finding && selected && r.URL.RawQuery == query
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if fail {
			w.WriteHeader(500)
		}
		_, _ = io.WriteString(w, `{"status":"synthetic fixture"}`)
	}))
	defer target.Close()
	seedID, taskID := uuid.NewString(), ""
	t.Cleanup(func() {
		if finding {
			cleanupAutopilotFindingProduct(t, database, taskID, seedID)
		} else {
			cleanupAutopilotHTTPProduct(t, database, taskID, seedID)
		}
	})
	profiles := `[{"id":"managed","enabled":true,"mode":"managed","managed_model":"qwen3.5-9b-q5_k_m"}]`
	env := []string{"FFUUZZ_AUTOPILOT_ENABLED=true", "FFUUZZ_LLM_BACKENDS=" + profiles, "FFUUZZ_LOCAL_MODEL_DIR=" + cache}
	limits := contract.DefaultLimits()
	limits.TargetAttempts, limits.Concurrency = 16, 1
	if finding {
		limits.TargetAttempts, limits.Rate = 256, 20
	}
	lifetime := time.Duration(limits.DurationSeconds)*time.Second + 4*time.Minute
	p := startProductWithLifetime(t, binary, dsn, dir, lifetime, env...)
	var initial localmodel.Status
	p.mustRequest(t, "GET", "/api/v1/local-model", nil, 200, &initial)
	if initial.State == "ready" || initial.State == "loading" {
		t.Fatal("app startup launched inference engine")
	}
	p.mustRequest(t, "POST", "/api/v1/local-model/prepare", localmodel.SetupRequest{ModelID: localmodel.ModelID, ExistingPath: weights}, 202, nil)
	deadline := time.Now().Add(2 * time.Minute)
	for {
		var status localmodel.Status
		p.mustRequest(t, "GET", "/api/v1/local-model", nil, 200, &status)
		if status.State == "stopped" && status.ModelAvailable {
			break
		}
		if status.State == "error" || time.Now().After(deadline) {
			t.Fatal("model preparation failed", status.State, status.ErrorCode)
		}
		time.Sleep(100 * time.Millisecond)
	}
	u, _ := url.Parse(target.URL)
	port, _ := strconv.Atoi(u.Port())
	seed := model.RecordingSession{ID: seedID, Kind: model.RecordingIndependent, SchemaVersion: 1, CreatedAt: time.Now().UTC(), Target: model.TargetInfo{Scheme: "http", Host: "127.0.0.1", Port: port, Path: "/status"}, Entries: []model.Exchange{{RequestID: uuid.NewString(), StartedAt: time.Now().UTC(), DurationMs: 1, Request: model.RequestData{Method: "GET", Path: "/status", Query: "q=seed"}, Response: model.ResponseData{Status: 200, Headers: map[string][]string{"Content-Type": {"application/json"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte(`{"status":"synthetic fixture"}`))}}}}
	var imported operations.ImportResult
	p.mustRequest(t, "POST", "/api/v1/recordings/import", map[string]any{"sessions": []model.RecordingSession{seed}}, 201, &imported)
	if imported.Imported != 1 {
		t.Fatal("fixture import failed")
	}
	created := autopilotProductCommand(t, p, "/api/v1/autopilot/tasks", contract.AutopilotCreateRequest{Goal: autopilotLiveHTTPGoal(finding), BackendID: "managed", Limits: limits}, uuid.NewString(), 201)
	taskID = created.Receipt.TaskID
	base := "/api/v1/autopilot/tasks/" + taskID
	snapshot := autopilotProductSnapshot(t, p, base)
	_ = autopilotProductCommand(t, p, base+"/configure", contract.AutopilotConfigureRequest{ExpectedRevision: snapshot.Task.Revision, RecordingIDs: []string{seedID}, Scope: contract.AutopilotScope{Targets: []contract.AutopilotTarget{{Origin: target.URL, AllowPaths: []string{"/status"}, ExcludePaths: []string{}, Methods: []string{"GET"}}}, Credentials: []contract.AutopilotCredential{}, Redirects: "none", AllowFuzzing: true, AllowReproduction: finding}}, uuid.NewString(), 202)
	_ = autopilotProductCommand(t, p, base+"/plan", nil, uuid.NewString(), 202)
	await := func(phase string, duration time.Duration, done func(contract.AutopilotSnapshot) bool) contract.AutopilotSnapshot {
		t.Helper()
		deadline := time.Now().Add(duration)
		lastRole := ""
		for time.Now().Before(deadline) {
			s := autopilotProductSnapshot(t, p, base)
			if done(s) {
				return s
			}
			if s.Task.State == contract.WaitingUser || s.Task.State.Terminal() {
				autopilotLiveLogSnapshot(t, s)
				t.Fatal("managed workflow did not autonomously complete", phase, s.Task.State)
			}
			role := "planner"
			for _, d := range s.Delegations {
				if d.Result == nil {
					role = "child role"
				}
			}
			if role != lastRole {
				t.Log("managed workflow", phase, "active role", role)
				lastRole = role
			}
			time.Sleep(250 * time.Millisecond)
		}
		t.Fatal("bounded managed workflow timeout", phase)
		return contract.AutopilotSnapshot{}
	}
	snapshot = await("planning", 3*time.Minute, func(s contract.AutopilotSnapshot) bool {
		return s.Task.State == contract.Ready && !autopilotProductTurnActive(s)
	})
	autopilotLiveHTTPAssertPlan(t, snapshot)
	if hits.Load() != 0 || len(snapshot.Delegations) != 0 {
		t.Fatal("work before Start")
	}
	start := contract.AutopilotStartRequest{ExpectedRevision: snapshot.Task.Revision, PlanVersion: snapshot.Task.PlanVersion, ConstraintsRef: snapshot.Task.ConstraintsRef}
	key := uuid.NewString()
	receipt := autopilotProductCommand(t, p, base+"/start", start, key, 202)
	snapshot = await("execution/report", time.Duration(limits.DurationSeconds)*time.Second, func(s contract.AutopilotSnapshot) bool { return s.Task.State.Terminal() })
	results := autopilotLiveHTTPReadyRoles(t, snapshot)
	if snapshot.Task.State != contract.Completed || snapshot.Task.Limits != limits {
		t.Fatal("managed task incomplete or limits changed")
	}
	var report contract.TaskReport
	reportPath := base + "/reports/" + snapshot.Task.ReportRef
	saved := map[string][]byte{}
	saved[reportPath] = p.mustRequest(t, "GET", reportPath, nil, 200, &report).body
	if report.Fallback || !report.CompletionEligible || !report.ManifestComplete || report.Accounting.ChildLaunches != 4 || report.Accounting.TargetAttempts != hits.Load() || report.Accounting.ModelCalls > limits.ModelCalls || report.Accounting.ModelCalls < 1 {
		t.Fatal("managed report is not complete or accounted")
	}
	var export struct {
		Report contract.TaskReport   `json:"report"`
		Source contract.ReportSource `json:"source"`
	}
	p.mustRequest(t, "GET", reportPath+"/export", nil, 200, &export)
	if !reflect.DeepEqual(export.Report, report) || !export.Source.ManifestComplete || !export.Source.CountsExact || len(export.Source.Gaps) != 0 {
		t.Fatal("managed report provenance incomplete")
	}
	autopilotLiveHTTPAssertRun(t, p, database, snapshot, export.Source, results["fuzzer"], finding)
	if finding {
		autopilotLiveHTTPAssertFinding(t, p, database, base, snapshot, report, export.Source, results, saved)
		assertAutopilotFindingProductBudget(t, database, taskID, hits.Load(), report.Accounting.ModelCalls, export.Source.Attempts[0].Ref)
	} else {
		if len(export.Source.Findings) != 0 || len(export.Source.Attempts) != 0 {
			t.Fatal("fabricated finding")
		}
		assertAutopilotHTTPProductBudget(t, database, taskID, hits.Load(), report.Accounting.ModelCalls)
	}
	beforeHits := hits.Load()
	p.stop(t)
	p = startProductWithLifetime(t, binary, dsn, dir, lifetime, env...)
	var restarted localmodel.Status
	p.mustRequest(t, "GET", "/api/v1/local-model", nil, 200, &restarted)
	if restarted.State == "ready" || restarted.State == "loading" {
		t.Fatal("restart launched a model")
	}
	recovered := autopilotProductSnapshot(t, p, base)
	if !reflect.DeepEqual(recovered.Delegations, snapshot.Delegations) || recovered.Task.Usage != snapshot.Task.Usage || recovered.Task.ReportRef != snapshot.Task.ReportRef {
		t.Fatal("restart changed durable work")
	}
	if again := autopilotProductCommand(t, p, base+"/start", start, key, 202); !reflect.DeepEqual(again, receipt) {
		t.Fatal("Start receipt changed")
	}
	autopilotProductReplay(t, p, base, recovered)
	for path, data := range saved {
		if string(p.mustRequest(t, "GET", path, nil, 200, nil).body) != string(data) {
			t.Fatal("restart changed immutable output")
		}
	}
	if hits.Load() != beforeHits {
		t.Fatal("restart repeated HTTP work")
	}
	if resultDir := os.Getenv("FFUUZZ_LIVE_MANAGED_RESULT_DIR"); resultDir != "" {
		name := "zero"
		if finding {
			name = "finding"
		}
		data, _ := json.MarshalIndent(map[string]any{"result": "PASS", "finding": finding, "model_calls": report.Accounting.ModelCalls, "target_requests": hits.Load(), "accounting": report.Accounting, "attempts": export.Source.Attempts, "roles_ready": 4, "no_fallback": !report.Fallback, "restart_no_engine_launch": true, "wire_accounting_independently_observed": false}, "", "  ")
		if err := os.WriteFile(filepath.Join(resultDir, name+".json"), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("managed engine HTTP PASS: finding=%t roles=4 model_calls=%d physical_target=%d; complete report and restart without engine launch", finding, report.Accounting.ModelCalls, hits.Load())
}
