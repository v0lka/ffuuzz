package cli

import (
	"context"
	"database/sql"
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
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
	"ffuuzz/internal/controlapi"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"github.com/google/uuid"
)

// Both quality checks use genuine model decisions for Planner and all four
// roles. The public product, engine, report source and ownership ledger are the
// same ones covered separately by the controlled HTTP acceptance tests.
func TestLiveAutopilotLocalModelHTTPZeroFindingsQuality(t *testing.T) {
	autopilotLiveHTTPQuality(t, false, false)
}

func TestLiveAutopilotLocalModelHTTPManagedFindingQuality(t *testing.T) {
	autopilotLiveHTTPQuality(t, true, false)
}

func TestLiveAutopilotLocalModelHTTPPlanningQuality(t *testing.T) {
	autopilotLiveHTTPQuality(t, true, true)
}

func autopilotLiveHTTPQuality(t *testing.T, managedFinding, planningOnly bool) {
	t.Helper()
	if os.Getenv("FFUUZZ_LIVE_AUTOPILOT_HTTP_TEST") != "1" {
		t.Skip("explicit real local model HTTP acceptance required")
	}
	dsn, binary := os.Getenv("FFUUZZ_PRODUCT_TEST_DSN"), os.Getenv("FFUUZZ_SMOKE_BINARY")
	if err := validateProductTestDSN(dsn); err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(binary) {
		t.Fatal("an explicitly built absolute FFUUZZ binary is required")
	}
	probe := autopilotNewLiveModelProbe(t, false)
	database, dir := productDatabase(t, dsn), t.TempDir()
	const secret = "AUTOPILOT_LIVE_HTTP_PRIVATE_CANARY"
	const body = `{"status":"synthetic fixture"}`
	probe.ForbidRequestValues(secret, dir)
	var hits atomic.Int64
	var targetMu sync.Mutex
	var failingQuery string
	var selected bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		hits.Add(1)
		if request.Method != http.MethodGet || request.URL.Path != "/status" {
			t.Errorf("params-only campaign changed the selected request: get=%t exact_path=%t allowed_child_path=%t", request.Method == http.MethodGet, request.URL.Path == "/status", strings.HasPrefix(request.URL.Path, "/status/"))
			w.WriteHeader(http.StatusForbidden)
			return
		}
		fail := false
		if managedFinding {
			// Reuse the controlled fixture behavior: the first changed query
			// yields one stable synthetic failure; the saved seed stays healthy.
			targetMu.Lock()
			if !selected && request.URL.RawQuery != "q=seed" {
				failingQuery, selected = request.URL.RawQuery, true
			}
			fail = selected && request.URL.RawQuery == failingQuery
			targetMu.Unlock()
		}
		w.Header().Set("Content-Type", "application/json")
		if fail {
			w.WriteHeader(http.StatusInternalServerError)
		}
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(target.Close)
	t.Cleanup(func() {
		t.Logf("actual model responses=%d, controlled Planner/Recon responses=%d, physical target requests=%d", probe.Calls(), probe.ScriptedCalls(), hits.Load())
		if probe.PreflightMode == "llama_cpp" {
			t.Logf("exact token counts=%d, generations with identical counted bytes=%d", probe.CountRequests(), probe.MatchedGenerations())
		}
	})
	seedID, taskID := uuid.NewString(), ""
	t.Cleanup(func() {
		if managedFinding {
			cleanupAutopilotFindingProduct(t, database, taskID, seedID)
		} else {
			cleanupAutopilotHTTPProduct(t, database, taskID, seedID)
		}
	})
	limits := contract.DefaultLimits()
	limits.TargetAttempts, limits.Concurrency = 16, 1
	if managedFinding {
		limits.TargetAttempts, limits.Rate = 256, 20
	}
	// Keep the task's original 30-minute duration and cumulative role/model
	// budgets. The process also permits bounded planning and shutdown around it.
	lifetime := time.Duration(limits.DurationSeconds)*time.Second + 4*time.Minute
	env := probe.Environment(t, "live_http_acceptance")
	p := startProductWithLifetime(t, binary, dsn, dir, lifetime, env...)
	u, err := url.Parse(target.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatal(err)
	}
	seed := model.RecordingSession{ID: seedID, Kind: model.RecordingIndependent, SchemaVersion: 1, CreatedAt: time.Now().UTC(), Target: model.TargetInfo{Scheme: "http", Host: "127.0.0.1", Port: port, Path: "/status"}, Entries: []model.Exchange{{RequestID: uuid.NewString(), StartedAt: time.Now().UTC(), DurationMs: 1, Request: model.RequestData{Method: http.MethodGet, Path: "/status", Query: "q=seed", Headers: map[string][]string{"X-Private-Fixture": {secret}}}, Response: model.ResponseData{Status: http.StatusOK, Headers: map[string][]string{"Content-Type": {"application/json"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte(body))}}}}
	var imported operations.ImportResult
	p.mustRequest(t, http.MethodPost, "/api/v1/recordings/import", map[string]any{"sessions": []model.RecordingSession{seed}}, http.StatusCreated, &imported)
	if imported.Imported != 1 || imported.Failed != 0 {
		t.Fatal("live HTTP fixture import failed")
	}
	// An omitted mode retains full planning. Effect permissions are separately
	// explicit in the configured scope; this task never uses saved_analysis.
	created := autopilotProductCommand(t, p, "/api/v1/autopilot/tasks", contract.AutopilotCreateRequest{Goal: autopilotLiveHTTPGoal(managedFinding), BackendID: "live_http_acceptance", Limits: limits}, uuid.NewString(), http.StatusCreated)
	if created.Receipt == nil || created.Receipt.TaskID == "" {
		t.Fatal("live HTTP task creation omitted its durable receipt")
	}
	taskID = created.Receipt.TaskID
	base := "/api/v1/autopilot/tasks/" + taskID
	snapshot := autopilotProductSnapshot(t, p, base)
	configure := contract.AutopilotConfigureRequest{ExpectedRevision: snapshot.Task.Revision, RecordingIDs: []string{seedID}, Scope: contract.AutopilotScope{Targets: []contract.AutopilotTarget{{Origin: target.URL, AllowPaths: []string{"/status"}, ExcludePaths: []string{}, Methods: []string{http.MethodGet}}}, Credentials: []contract.AutopilotCredential{}, Redirects: "none", AllowFuzzing: true, AllowReproduction: managedFinding}}
	_ = autopilotProductCommand(t, p, base+"/configure", configure, uuid.NewString(), http.StatusAccepted)
	_ = autopilotProductCommand(t, p, base+"/plan", nil, uuid.NewString(), http.StatusAccepted)
	answered := map[string]bool{}
	minimumFollowupTurns := 0
	await := func(phase string, window time.Duration, done func(contract.AutopilotSnapshot) bool) contract.AutopilotSnapshot {
		t.Helper()
		deadline := time.Now().Add(window)
		var latest contract.AutopilotSnapshot
		for time.Now().Before(deadline) {
			latest = autopilotProductSnapshot(t, p, base)
			settledAnswers := len(latest.Turns) >= minimumFollowupTurns
			for question := range answered {
				applied := false
				for _, message := range latest.Messages {
					applied = applied || message.Kind == "answer" && message.QuestionID == question && message.Applied
				}
				settledAnswers = settledAnswers && applied
			}
			if done(latest) && (phase != "planning" || settledAnswers) {
				return latest
			}
			if latest.Task.State == contract.WaitingUser && !autopilotProductTurnActive(latest) {
				if phase != "planning" || len(answered) >= 2 || len(latest.Delegations) != 0 || hits.Load() != 0 {
					autopilotLiveLogSnapshot(t, latest)
					t.Fatalf("real HTTP model exceeded the bounded planning clarification flow: phase=%s answered=%d", phase, len(answered))
				}
				question := autopilotLiveHTTPUnansweredQuestion(latest, answered)
				if question == "" {
					t.Fatal("HTTP planning entered waiting_user without an unanswered question")
				}
				// Repeat fixture facts and the already configured permissions.
				// Never derive new authority or repair arguments from model text.
				answer := contract.AutopilotAnswerRequest{ExpectedRevision: latest.Task.Revision, QuestionID: question, Text: "The selected snapshot is the intended saved GET /status?q=seed exchange with status 200. The configured loopback origin and GET /status are the entire scope. No other inputs are available. " + autopilotLiveHTTPGoal(managedFinding)}
				_ = autopilotProductCommand(t, p, base+"/answers", answer, uuid.NewString(), http.StatusAccepted)
				answered[question] = true
				minimumFollowupTurns = len(latest.Turns) + 1
				t.Logf("answered bounded live HTTP fixture clarification %d", len(answered))
				continue
			}
			if latest.Task.State.Terminal() || phase == "planning" && len(latest.Turns) > 0 && len(latest.Turns) >= minimumFollowupTurns && !autopilotProductTurnActive(latest) {
				autopilotLiveLogSnapshot(t, latest)
				t.Fatalf("real HTTP model did not complete %s: state=%s", phase, latest.Task.State)
			}
			time.Sleep(250 * time.Millisecond)
		}
		autopilotLiveLogSnapshot(t, latest)
		t.Fatalf("real HTTP model exceeded its bounded %s window: state=%s usage=%+v", phase, latest.Task.State, latest.Task.Usage)
		return contract.AutopilotSnapshot{}
	}
	snapshot = await("planning", 3*time.Minute, func(v contract.AutopilotSnapshot) bool {
		return v.Task.State == contract.Ready && !autopilotProductTurnActive(v) && len(v.Turns) > 0 && v.Turns[len(v.Turns)-1].Status == "completed" && v.Turns[len(v.Turns)-1].Failure == nil
	})
	autopilotLiveHTTPAssertPlan(t, snapshot)
	if len(snapshot.Delegations) != 0 || hits.Load() != 0 || snapshot.Task.Usage.TargetAttempts != 0 || snapshot.Task.PlanningMode != contract.PlanningModeUnrestricted || snapshot.Task.Limits != limits {
		t.Fatal("live HTTP planning changed intent, budgets or dispatched work before Start")
	}
	if planningOnly {
		t.Log("Planning-only evidence: requested Recon/Fuzzer/Triage graph accepted; no Start, delegation or target traffic. Full HTTP quality is a separate test.")
		return
	}
	start := contract.AutopilotStartRequest{ExpectedRevision: snapshot.Task.Revision, PlanVersion: snapshot.Task.PlanVersion, ConstraintsRef: snapshot.Task.ConstraintsRef}
	startKey := uuid.NewString()
	started := autopilotProductCommand(t, p, base+"/start", start, startKey, http.StatusAccepted)
	if again := autopilotProductCommand(t, p, base+"/start", start, startKey, http.StatusAccepted); !reflect.DeepEqual(again, started) {
		t.Fatal("live HTTP Start retry changed its receipt")
	}
	executionStarted := time.Now()
	snapshot = await("execution/report", time.Duration(limits.DurationSeconds)*time.Second, func(v contract.AutopilotSnapshot) bool { return v.Task.State.Terminal() })
	results := autopilotLiveHTTPReadyRoles(t, snapshot)
	if snapshot.Task.State != contract.Completed || snapshot.Task.ReportRef == "" || snapshot.Task.PlanningMode != contract.PlanningModeUnrestricted || snapshot.Task.Limits != limits {
		autopilotLiveLogSnapshot(t, snapshot)
		t.Fatalf("real HTTP task did not complete: state=%s report_present=%t", snapshot.Task.State, snapshot.Task.ReportRef != "")
	}
	var report contract.TaskReport
	reportPath := base + "/reports/" + snapshot.Task.ReportRef
	savedResponses := map[string][]byte{}
	savedResponses[reportPath] = p.mustRequest(t, http.MethodGet, reportPath, nil, http.StatusOK, &report).body
	if report.Fallback || !report.CompletionEligible || !report.ManifestComplete || report.ReportingStatus != "completed" || report.Accounting.ChildLaunches != 4 || report.Accounting.TargetAttempts != hits.Load() || hits.Load() < 1 || hits.Load() > limits.TargetAttempts || report.Accounting.InputTokens <= 0 || report.Accounting.OutputTokens <= 0 {
		t.Fatalf("real HTTP report did not settle complete physical/model work: fallback=%t eligible=%t target_attempts=%d hits=%d model_calls=%d", report.Fallback, report.CompletionEligible, report.Accounting.TargetAttempts, hits.Load(), report.Accounting.ModelCalls)
	}
	probe.AssertAccounting(t, report.Accounting.ModelCalls)
	if report.Accounting.InputTokens != probe.InputTokens() || report.Accounting.OutputTokens != probe.OutputTokens() {
		t.Fatal("real HTTP report token accounting differs from actual provider usage")
	}
	var exported struct {
		Report contract.TaskReport   `json:"report"`
		Source contract.ReportSource `json:"source"`
	}
	p.mustRequest(t, http.MethodGet, reportPath+"/export", nil, http.StatusOK, &exported)
	source := exported.Source
	if !reflect.DeepEqual(exported.Report, report) || source.PlanningMode != contract.PlanningModeUnrestricted || len(source.Runs) != 1 || len(source.Gaps) != 0 || len(source.BlockingGaps) != 0 || !source.ManifestComplete || !source.CountsExact {
		t.Fatal("real HTTP report lost complete immutable provenance")
	}
	autopilotLiveHTTPAssertRun(t, p, database, snapshot, source, results["fuzzer"], managedFinding)
	if managedFinding {
		autopilotLiveHTTPAssertFinding(t, p, database, base, snapshot, report, source, results, savedResponses)
		assertAutopilotFindingProductBudget(t, database, taskID, hits.Load(), probe.Calls(), source.Attempts[0].Ref)
	} else {
		var fuzzer roles.FuzzerData
		var triage roles.TriageData
		if json.Unmarshal(results["fuzzer"].Data, &fuzzer) != nil || json.Unmarshal(results["triage"].Data, &triage) != nil || len(fuzzer.FindingRefs) != 0 || len(triage.FindingRefs) != 0 || len(triage.EvidenceRefs) != 0 || len(triage.AttemptRefs) != 0 || len(triage.Assessments) != 0 || len(snapshot.AttemptRefs) != 0 || len(source.Attempts) != 0 || len(source.Findings) != 0 || source.UniqueFindings != 0 || source.RawFindings != 0 || source.FindingRunAssociations != 0 || len(report.PriorityFindingIDs) != 0 {
			t.Fatal("real HTTP zero-findings task fabricated finding or attempt references")
		}
		assertAutopilotHTTPProductBudget(t, database, taskID, hits.Load(), probe.Calls())
	}
	var manifest struct {
		Findings []contract.ReportFinding `json:"findings"`
		Total    int                      `json:"total"`
	}
	p.mustRequest(t, http.MethodGet, reportPath+"/manifest?limit=1&offset=0", nil, http.StatusOK, &manifest)
	if !autopilotHTTPFixtureManifestMatches(manifest.Findings, manifest.Total, source.Findings) {
		t.Fatal("real HTTP complete manifest differs from its immutable source")
	}
	for _, path := range []string{base, reportPath, reportPath + "/export"} {
		raw := p.mustRequest(t, http.MethodGet, path, nil, http.StatusOK, nil).body
		autopilotLiveHTTPAssertPublic(t, raw, secret, dir)
	}
	for _, raw := range savedResponses {
		autopilotLiveHTTPAssertPublic(t, raw, secret, dir)
	}
	autopilotProductReplay(t, p, base, snapshot)
	beforeHits, beforeCalls := hits.Load(), probe.Calls()
	p.stop(t)
	p = startProductWithLifetime(t, binary, dsn, dir, lifetime, env...)
	recovered := autopilotProductSnapshot(t, p, base)
	if recovered.Task.State != contract.Completed || recovered.Task.ReportRef != snapshot.Task.ReportRef || !reflect.DeepEqual(recovered.Delegations, snapshot.Delegations) || !reflect.DeepEqual(recovered.AttemptRefs, snapshot.AttemptRefs) {
		t.Fatal("live HTTP restart replaced accepted results or attempt history")
	}
	for path, expected := range savedResponses {
		if retained := p.mustRequest(t, http.MethodGet, path, nil, http.StatusOK, nil); string(retained.body) != string(expected) {
			t.Fatal("live HTTP restart regenerated an immutable report or attempt")
		}
	}
	if again := autopilotProductCommand(t, p, base+"/start", start, startKey, http.StatusAccepted); !reflect.DeepEqual(again, started) {
		t.Fatal("live HTTP restart lost the original Start receipt")
	}
	autopilotProductReplay(t, p, base, recovered)
	if hits.Load() != beforeHits || probe.Calls() != beforeCalls {
		t.Fatal("live HTTP restart or command recovery repeated model/target work")
	}
	t.Logf("real model %s HTTP acceptance: managed_finding=%t roles=4 calls=%d requests=%d clarifications=%d execution/report=%s; restart added no work", probe.Model, managedFinding, probe.Calls(), hits.Load(), len(answered), time.Since(executionStarted).Round(time.Millisecond))
}

func autopilotLiveHTTPGoal(managedFinding bool) string {
	goal := "Use the selected saved GET /status?q=seed exchange on the configured local fixture. Prepare exactly three required analysis steps: Recon inspects the selected snapshot; Fuzzer depends on Recon and runs one finite existing-engine campaign with params mutations; Triage depends on Fuzzer and assesses every finding from that exact finished run. Fuzzer must use completion_condition run_terminal, observe FINISHED and retain the returned operation, campaign, run and statistics references. "
	if managedFinding {
		goal += "Use a campaign with max_tests 32, workers 1, rps 20 and duration_seconds 10. The fixture has a synthetic server-error behavior for one changed query while the saved seed is healthy. Triage must request one managed reproduction with runs 3 for the finding and observe its terminal result, preserving its evidence and exact finding/run/attempt references. Reproduction is explicitly allowed in the configured scope. The final report should prioritize the captured synthetic finding and retain the managed measurements. "
	} else {
		goal += "Use a campaign with max_tests 1, workers 1, rps 5 and duration_seconds 5. This fixture always returns HTTP 200; zero findings is a complete valid result. Reproduction is disabled and must not be requested. "
	}
	return goal + "Do not send target traffic before explicit user Start. After Start, delegate the accepted analysis steps and use their retained results. The application prepares its own Reporter step after analysis; do not add a Reporter to your analysis plan. Report only observed facts, with the complete finding manifest and no invented coverage or findings."
}

func autopilotLiveHTTPUnansweredQuestion(snapshot contract.AutopilotSnapshot, answered map[string]bool) string {
	for _, message := range snapshot.Messages {
		if message.Kind != "question" || answered[message.ID] {
			continue
		}
		closed := false
		for _, answer := range snapshot.Messages {
			closed = closed || answer.Kind == "answer" && answer.QuestionID == message.ID
		}
		if !closed {
			return message.ID
		}
	}
	return ""
}

func autopilotLiveHTTPAssertPlan(t *testing.T, snapshot contract.AutopilotSnapshot) {
	t.Helper()
	byRole := map[string]contract.AutopilotStep{}
	for _, step := range snapshot.Steps {
		if !step.Required || step.Status != "pending" || byRole[step.Role].ID != "" {
			t.Fatal("real HTTP plan did not retain three distinct required pending roles")
		}
		byRole[step.Role] = step
	}
	if len(snapshot.Steps) != 3 || byRole["recon"].ID == "" || byRole["fuzzer"].ID == "" || byRole["triage"].ID == "" || len(byRole["recon"].DependsOn) != 0 || !reflect.DeepEqual(byRole["fuzzer"].DependsOn, []string{byRole["recon"].ID}) || !reflect.DeepEqual(byRole["triage"].DependsOn, []string{byRole["fuzzer"].ID}) {
		autopilotLiveLogSnapshot(t, snapshot)
		t.Fatal("real HTTP model did not prepare the requested Recon → Fuzzer → Triage dependency graph")
	}
}

func autopilotLiveHTTPReadyRoles(t *testing.T, snapshot contract.AutopilotSnapshot) map[string]*contract.RoleResult {
	t.Helper()
	results := map[string]*contract.RoleResult{}
	for _, delegation := range snapshot.Delegations {
		role := ""
		for _, step := range snapshot.Steps {
			if step.ID == delegation.StepID {
				role = step.Role
				if step.Status != "completed" {
					t.Fatal("real HTTP role retained an incomplete step")
				}
			}
		}
		if delegation.Status != "completed" || delegation.Result == nil || delegation.Result.Outcome != "ready" || delegation.Failure != nil || delegation.CleanupPending || roles.ValidateResult(role, delegation.Result) != nil || results[role] != nil {
			autopilotLiveLogSnapshot(t, snapshot)
			t.Fatal("real HTTP model did not commit one validated ready result for each role")
		}
		results[role] = delegation.Result
	}
	if len(results) != 4 || results["recon"] == nil || results["fuzzer"] == nil || results["triage"] == nil || results["reporter"] == nil {
		autopilotLiveLogSnapshot(t, snapshot)
		t.Fatal("real HTTP execution omitted a native role boundary")
	}
	return results
}

func autopilotLiveHTTPAssertRun(t *testing.T, p *productProcess, database *sql.DB, snapshot contract.AutopilotSnapshot, source contract.ReportSource, result *contract.RoleResult, managedFinding bool) {
	t.Helper()
	run := source.Runs[0]
	ownedRuns := 0
	for _, resource := range snapshot.Resources {
		if resource.Status != "terminal" {
			t.Fatal("real HTTP resource did not settle before report publication")
		}
		if resource.Kind == "run" {
			ownedRuns++
			if resource.ResourceID != run.CampaignRef || resource.RunID != run.RunRef {
				t.Fatal("real HTTP report substituted a different owned run")
			}
		}
	}
	if ownedRuns != 1 || run.Status != "FINISHED" || !run.StatisticsAvailable {
		t.Fatal("real HTTP task did not retain exactly one finished run with statistics")
	}
	var campaign controlapi.CampaignView
	p.mustRequest(t, http.MethodGet, "/api/v1/campaigns/"+run.CampaignRef, nil, http.StatusOK, &campaign)
	var stats model.CampaignStats
	p.mustRequest(t, http.MethodGet, "/api/v1/campaigns/"+run.CampaignRef+"/stats", nil, http.StatusOK, &stats)
	maxTests := int64(1)
	if managedFinding {
		maxTests = 32
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var rawConfig []byte
	if err := database.QueryRowContext(ctx, `SELECT config FROM campaigns WHERE id=$1`, run.CampaignRef).Scan(&rawConfig); err != nil {
		t.Fatal("read exact owned campaign settings", err)
	}
	var config model.CampaignConfig
	if json.Unmarshal(rawConfig, &config) != nil {
		t.Fatal("owned campaign settings are unreadable")
	}
	rps, duration := 5, 5
	if managedFinding {
		rps, duration = 20, 10
	}
	t.Logf("saved campaign: max_tests=%d workers=%d rps=%d duration=%d params=%t path_query=%t headers=%t json_body=%t; generated=%d attempted=%d failed=%d", config.Limits.MaxTests, config.Limits.Workers, config.Limits.RPS, config.Limits.DurationSec, config.Mutations.Params, config.Mutations.PathQuery, config.Mutations.Headers, config.Mutations.JSONBody, stats.Execution.TasksGenerated, stats.Execution.TasksAttempted, stats.Execution.TasksFailed)
	if int64(config.Limits.MaxTests) != maxTests || config.Limits.Workers != 1 || config.Limits.RPS != rps || config.Limits.DurationSec != duration || !config.Mutations.Params || config.Mutations.PathQuery || config.Mutations.Headers || config.Mutations.JSONBody {
		t.Fatal("real Fuzzer did not preserve the requested campaign settings/categories")
	}
	if campaign.Status != model.CampaignFinished || campaign.ActiveRunID != run.RunRef || stats.RunID != run.RunRef || !stats.Execution.Available || stats.Execution.TasksGenerated != maxTests || stats.Execution.TasksAttempted != maxTests || stats.Execution.TasksFailed != 0 || int64(stats.TestsTotal) != run.TestsTotal || stats.TestsTotal < 0 || int64(stats.TestsTotal) > maxTests || managedFinding && stats.TestsTotal == 0 {
		t.Fatal("real HTTP run omitted its exact bounded engine statistics")
	}
	var fuzzer roles.FuzzerData
	if json.Unmarshal(result.Data, &fuzzer) != nil || !reflect.DeepEqual(fuzzer.RunRefs, []string{run.RunRef}) || !reflect.DeepEqual(fuzzer.CampaignRefs, []string{run.CampaignRef}) || !reflect.DeepEqual(fuzzer.StatisticsRefs, []string{run.RunRef}) || fuzzer.PendingObservation || fuzzer.CompletionCondition != "run_terminal" {
		t.Fatal("real Fuzzer result lost exact terminal campaign/run provenance")
	}
	var status string
	var tests, rawFindings, associations, uniqueFindings int64
	if err := database.QueryRowContext(ctx, `SELECT status,tests_done,findings_total FROM campaign_runs WHERE campaign_id=$1 AND id=$2`, run.CampaignRef, run.RunRef).Scan(&status, &tests, &rawFindings); err != nil {
		t.Fatal("read real HTTP owned run counters", err)
	}
	if err := database.QueryRowContext(ctx, `SELECT count(*),count(DISTINCT finding_id) FROM finding_occurrences WHERE campaign_id=$1 AND run_id=$2`, run.CampaignRef, run.RunRef).Scan(&associations, &uniqueFindings); err != nil {
		t.Fatal("read real HTTP finding associations", err)
	}
	if status != run.Status || tests != run.TestsTotal || rawFindings != run.RawFindings || rawFindings != source.RawFindings || associations != int64(source.FindingRunAssociations) || uniqueFindings != int64(source.UniqueFindings) {
		t.Fatal("real HTTP report changed formal run, unique-finding or association counts")
	}
}

func autopilotLiveHTTPAssertFinding(t *testing.T, p *productProcess, database *sql.DB, base string, snapshot contract.AutopilotSnapshot, report contract.TaskReport, source contract.ReportSource, results map[string]*contract.RoleResult, savedResponses map[string][]byte) {
	t.Helper()
	if len(source.Findings) != 1 || source.UniqueFindings != 1 || source.FindingRunAssociations != 1 || source.RawFindings < 1 || len(source.Attempts) != 1 || len(snapshot.AttemptRefs) != 1 {
		t.Fatal("real HTTP managed finding report omitted its single finding or attempt")
	}
	finding, run, attempt := source.Findings[0], source.Runs[0], source.Attempts[0]
	if !reflect.DeepEqual(finding.RunRefs, []string{run.RunRef}) || finding.EvidenceState != "ready" || finding.EvidenceRef == "" || attempt.Ref != snapshot.AttemptRefs[0] || attempt.FindingRef != finding.FindingRef || attempt.RunRef != run.RunRef || attempt.State != contract.AttemptCompleted || attempt.Result.Verdict != "reproduced" || attempt.Result.Runs != 3 || attempt.Result.CompletedRuns != 3 || attempt.Result.MatchedRuns != 3 || attempt.Result.HealthyControls != 6 || !reflect.DeepEqual(report.PriorityFindingIDs, []string{finding.FindingRef}) {
		t.Fatal("real model changed managed comparison provenance or 3/3 measurements")
	}
	var fuzzer roles.FuzzerData
	var triage roles.TriageData
	if json.Unmarshal(results["fuzzer"].Data, &fuzzer) != nil || json.Unmarshal(results["triage"].Data, &triage) != nil || !reflect.DeepEqual(fuzzer.FindingRefs, []string{finding.FindingRef}) || !reflect.DeepEqual(triage.FindingRefs, []string{finding.FindingRef}) || !reflect.DeepEqual(triage.EvidenceRefs, []string{attempt.EvidenceRef}) || !reflect.DeepEqual(triage.AttemptRefs, []string{attempt.Ref}) || len(triage.Assessments) != 1 || triage.Assessments[0].FindingRef != finding.FindingRef || !reflect.DeepEqual(triage.Assessments[0].EvidenceRefs, []string{attempt.EvidenceRef}) {
		t.Fatal("real Fuzzer/Triage results omitted observed finding, evidence or managed attempt references")
	}
	var publicAttempt contract.ReportAttempt
	attemptPath := base + "/attempts/" + attempt.Ref
	savedResponses[attemptPath] = p.mustRequest(t, http.MethodGet, attemptPath, nil, http.StatusOK, &publicAttempt).body
	if !reflect.DeepEqual(publicAttempt, attempt) {
		t.Fatal("public managed attempt differs from captured real-model report")
	}
	var publicFinding model.Finding
	p.mustRequest(t, http.MethodGet, "/api/v1/findings/"+finding.FindingRef, nil, http.StatusOK, &publicFinding)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var findingType, status, severity string
	if err := database.QueryRowContext(ctx, `SELECT type,status,severity FROM findings WHERE campaign_id=$1 AND id=$2`, run.CampaignRef, finding.FindingRef).Scan(&findingType, &status, &severity); err != nil {
		t.Fatal("read code-owned real HTTP finding classification", err)
	}
	if finding.Type != findingType || finding.Status != status || finding.Severity != severity || string(publicFinding.Type) != findingType || string(publicFinding.Status) != status || string(publicFinding.Severity) != severity {
		t.Fatal("model advice rewrote formal finding type, status or severity")
	}
}

func autopilotLiveHTTPAssertPublic(t *testing.T, raw []byte, privateValues ...string) {
	t.Helper()
	for _, private := range append(privateValues, "claim_id", "request_key", "key_hash", "fingerprint") {
		if private != "" && strings.Contains(string(raw), private) {
			t.Error("real HTTP public projection exposed private fixture or execution data")
		}
	}
}
