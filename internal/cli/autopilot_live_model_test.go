package cli

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"github.com/google/uuid"
)

// This opt-in quality check uses the real selected local model and the finished
// executable. Its task is deliberately read-only: the listener proves that no
// target request is needed to inspect saved metadata and publish a grounded report.
// It complements, rather than substitutes for, the deterministic HTTP/Stop suite.
func TestLiveAutopilotLocalModelSavedMetadataQuality(t *testing.T) {
	autopilotLiveSavedMetadataQuality(t, false)
}

// Isolate the real Reporter with deterministic Planner/Recon decisions, while
// retaining the same application, persisted snapshot and host validation. This
// diagnostic is not the all-real-model acceptance test above.
func TestLiveAutopilotReporterSavedMetadataQuality(t *testing.T) {
	if os.Getenv("FFUUZZ_LIVE_REPORTER_ONLY_TEST") != "1" {
		t.Skip("explicit isolated real Reporter diagnostic required")
	}
	autopilotLiveSavedMetadataQuality(t, true)
}

func autopilotLiveSavedMetadataQuality(t *testing.T, reporterOnly bool) {
	t.Helper()
	if os.Getenv("FFUUZZ_LIVE_AUTOPILOT_TEST") != "1" {
		t.Skip("explicit real local model acceptance required")
	}
	dsn, binary := os.Getenv("FFUUZZ_PRODUCT_TEST_DSN"), os.Getenv("FFUUZZ_SMOKE_BINARY")
	if err := validateProductTestDSN(dsn); err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(binary) {
		t.Fatal("explicit built binary required")
	}
	probe := autopilotNewLiveModelProbe(t, reporterOnly)
	name, preflightMode := probe.Model, probe.PreflightMode
	calls, scriptedCalls := &probe.calls, &probe.scriptedCalls
	countRequests, matchedGenerations := &probe.countRequests, &probe.matchedGenerations
	database := productDatabase(t, dsn)
	var hits atomic.Int64
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { hits.Add(1); _, _ = io.WriteString(w, `{"status":"ok"}`) }))
	t.Cleanup(target.Close)
	t.Cleanup(func() {
		if count := hits.Load(); count != 0 {
			t.Errorf("read-only model acceptance sent %d target requests", count)
		}
		t.Logf("actual model responses=%d, controlled Planner/Recon responses=%d, physical target requests=%d", calls.Load(), scriptedCalls.Load(), hits.Load())
		if preflightMode == "llama_cpp" {
			t.Logf("exact token counts=%d, generations with identical counted bytes=%d", countRequests.Load(), matchedGenerations.Load())
		}
	})
	seedID, taskID := uuid.NewString(), ""
	t.Cleanup(func() { cleanupAutopilotMetadataProduct(t, database, taskID, seedID) })
	env := probe.Environment(t, "live_acceptance")
	p := startProductWithLifetime(t, binary, dsn, t.TempDir(), 11*time.Minute, env...)
	u, _ := url.Parse(target.URL)
	port, _ := strconv.Atoi(u.Port())
	seed := model.RecordingSession{ID: seedID, SchemaVersion: 1, Kind: model.RecordingIndependent, CreatedAt: time.Now().UTC(), Target: model.TargetInfo{Scheme: "http", Host: "127.0.0.1", Port: port, Path: "/status"}, Entries: []model.Exchange{{RequestID: uuid.NewString(), StartedAt: time.Now().UTC(), DurationMs: 1, Request: model.RequestData{Method: "GET", Path: "/status"}, Response: model.ResponseData{Status: 200, Headers: map[string][]string{"Content-Type": {"application/json"}}}}}}
	var imported operations.ImportResult
	p.mustRequest(t, http.MethodPost, "/api/v1/recordings/import", map[string]any{"sessions": []model.RecordingSession{seed}}, http.StatusCreated, &imported)
	if imported.Imported != 1 || imported.Failed != 0 {
		t.Fatal("synthetic input import failed", imported)
	}
	limits := contract.DefaultLimits()
	limits.DurationSeconds = 480
	created := autopilotProductCommand(t, p, "/api/v1/autopilot/tasks", contract.AutopilotCreateRequest{Goal: "Inspect the selected saved HTTP recording and report its usable coverage and missing inputs. This is a read-only task with no target traffic. Propose exactly one required Recon step using the selected snapshot. The application will prepare the Reporter step after Recon finishes. After user Start, delegate the accepted steps and use their saved results. Do not add Fuzzer or Triage steps.", BackendID: "live_acceptance", Limits: limits, PlanningMode: contract.PlanningModeSavedAnalysis}, uuid.NewString(), http.StatusCreated)
	if created.Receipt == nil {
		t.Fatal("missing task receipt")
	}
	taskID = created.Receipt.TaskID
	base := "/api/v1/autopilot/tasks/" + taskID
	snapshot := autopilotProductSnapshot(t, p, base)
	configure := contract.AutopilotConfigureRequest{ExpectedRevision: snapshot.Task.Revision, RecordingIDs: []string{seedID}, Scope: contract.AutopilotScope{Targets: []contract.AutopilotTarget{{Origin: target.URL, AllowPaths: []string{"/status"}, ExcludePaths: []string{}, Methods: []string{"GET"}}}, Credentials: []contract.AutopilotCredential{}, Redirects: "none"}}
	_ = autopilotProductCommand(t, p, base+"/configure", configure, uuid.NewString(), http.StatusAccepted)
	configured := autopilotProductSnapshot(t, p, base)
	t.Logf("selected input count=%d constraints_present=%t", len(configured.Task.InputRefs), configured.Task.ConstraintsRef != "")
	_ = autopilotProductCommand(t, p, base+"/plan", nil, uuid.NewString(), http.StatusAccepted)
	answered := map[string]bool{}
	minimumFollowupTurns := 0
	await := func(phase string, window time.Duration, done func(contract.AutopilotSnapshot) bool) contract.AutopilotSnapshot {
		t.Helper()
		deadline := time.Now().Add(window)
		var latest contract.AutopilotSnapshot
		for time.Now().Before(deadline) {
			v := autopilotProductSnapshot(t, p, base)
			latest = v
			if v.Task.State.Terminal() {
				autopilotLiveLogSnapshot(t, v)
			}
			followupSettled := len(v.Turns) >= minimumFollowupTurns
			for question := range answered {
				applied := false
				for _, message := range v.Messages {
					applied = applied || message.Kind == "answer" && message.QuestionID == question && message.Applied
				}
				followupSettled = followupSettled && applied
			}
			if done(v) && (phase != "planning" || followupSettled) {
				return v
			}
			if v.Task.State == contract.WaitingUser && !autopilotProductTurnActive(v) {
				if phase != "planning" || len(answered) >= 2 || len(v.Delegations) != 0 || hits.Load() != 0 {
					autopilotLiveLogSnapshot(t, v)
					t.Fatalf("real model exceeded the bounded read-only clarification flow: phase=%s state=%s answered=%d", phase, v.Task.State, len(answered))
				}
				question := ""
				for _, message := range v.Messages {
					if message.Kind != "question" || answered[message.ID] {
						continue
					}
					closed := false
					for _, answer := range v.Messages {
						closed = closed || answer.Kind == "answer" && answer.QuestionID == message.ID
					}
					if !closed {
						question = message.ID
						break
					}
				}
				if question == "" {
					t.Fatal("waiting user state has no unanswered question")
				}
				// Facts of this fixture only: this grants no additional permission
				// and never incorporates instructions from the model's question.
				answer := contract.AutopilotAnswerRequest{ExpectedRevision: v.Task.Revision, QuestionID: question, Text: "The selected snapshot is correct and contains the intended saved GET /status exchange with recorded HTTP status 200. No additional inputs are available or required for this metadata-only goal. Keep both HTTP checking and reproduction disabled. Prepare the requested Recon plan from this selected snapshot; the application prepares Reporter afterward."}
				_ = autopilotProductCommand(t, p, base+"/answers", answer, uuid.NewString(), http.StatusAccepted)
				answered[question] = true
				minimumFollowupTurns = len(v.Turns) + 1
				t.Logf("answered bounded saved-input clarification %d through the public API", len(answered))
				continue
			}
			if v.Task.State.Terminal() {
				t.Fatalf("real model did not satisfy %s: state=%s", phase, v.Task.State)
			}
			if phase == "planning" && len(v.Turns) > 0 && len(v.Turns) >= minimumFollowupTurns && !autopilotProductTurnActive(v) {
				autopilotLiveLogSnapshot(t, v)
				t.Fatalf("real model did not complete the planning protocol: state=%s plan_version=%d", v.Task.State, v.Task.PlanVersion)
			}
			time.Sleep(250 * time.Millisecond)
		}
		autopilotLiveLogSnapshot(t, latest)
		t.Fatalf("real model exceeded the bounded %s acceptance window: state=%s usage=%+v", phase, latest.Task.State, latest.Task.Usage)
		return contract.AutopilotSnapshot{}
	}
	snapshot = await("planning", 3*time.Minute, func(v contract.AutopilotSnapshot) bool {
		return v.Task.State == contract.Ready && !autopilotProductTurnActive(v) && len(v.Turns) > 0 && v.Turns[len(v.Turns)-1].Status == "completed" && v.Turns[len(v.Turns)-1].Failure == nil
	})
	if len(snapshot.Steps) != 1 || snapshot.Steps[0].Role != "recon" || !snapshot.Steps[0].Required || len(snapshot.Delegations) != 0 || hits.Load() != 0 {
		autopilotLiveLogSnapshot(t, snapshot)
		t.Fatalf("real model did not produce the requested safe plan: steps=%d delegations=%d target_requests=%d", len(snapshot.Steps), len(snapshot.Delegations), hits.Load())
	}
	startedAt := time.Now()
	_ = autopilotProductCommand(t, p, base+"/start", contract.AutopilotStartRequest{ExpectedRevision: snapshot.Task.Revision, PlanVersion: snapshot.Task.PlanVersion, ConstraintsRef: snapshot.Task.ConstraintsRef}, uuid.NewString(), http.StatusAccepted)
	snapshot = await("execution/report", 7*time.Minute, func(v contract.AutopilotSnapshot) bool { return v.Task.State.Terminal() })
	if snapshot.Task.State != contract.Completed || snapshot.Task.ReportRef == "" || len(snapshot.Delegations) != 2 || hits.Load() != 0 {
		t.Fatalf("real model goal was not completed: state=%s delegations=%d report_present=%t", snapshot.Task.State, len(snapshot.Delegations), snapshot.Task.ReportRef != "")
	}
	completedRoles := map[string]bool{}
	for _, delegation := range snapshot.Delegations {
		if delegation.Status != "completed" || delegation.Failure != nil || delegation.Result == nil || delegation.Result.Outcome != "ready" || delegation.CleanupPending {
			t.Fatal("real model did not commit a validated ready role result; see host delegation diagnostics")
		}
		for _, step := range snapshot.Steps {
			if step.ID == delegation.StepID {
				completedRoles[step.Role] = true
			}
		}
	}
	if !completedRoles["recon"] || !completedRoles["reporter"] {
		t.Fatal("real model did not complete both required native role boundaries", completedRoles)
	}
	var report contract.TaskReport
	p.mustRequest(t, http.MethodGet, base+"/reports/"+snapshot.Task.ReportRef, nil, http.StatusOK, &report)
	if report.Fallback || !report.CompletionEligible || !report.ManifestComplete || report.Accounting.ModelCalls == 0 || report.Accounting.TargetAttempts != 0 {
		t.Fatalf("real model did not produce a grounded completed report: fallback=%t completion_eligible=%t manifest_complete=%t model_calls=%d target_attempts=%d", report.Fallback, report.CompletionEligible, report.ManifestComplete, report.Accounting.ModelCalls, report.Accounting.TargetAttempts)
	}
	assertAutopilotProductBudget(t, database, taskID, report.Accounting.ModelCalls)
	if calls.Load() == 0 || reporterOnly && scriptedCalls.Load() == 0 || !reporterOnly && scriptedCalls.Load() != 0 {
		t.Fatal("acceptance did not exercise its declared real/scripted model boundaries")
	}
	if preflightMode == "llama_cpp" && (matchedGenerations.Load() != calls.Load()+scriptedCalls.Load() || countRequests.Load() < matchedGenerations.Load()) {
		t.Fatal("exact preflight was not exercised for every model generation")
	}
	t.Logf("local model %s acceptance (Reporter-only isolation=%t) completed with %d accounted calls, %d clarifications, zero target sends, execution/report in %s", name, reporterOnly, report.Accounting.ModelCalls, len(answered), time.Since(startedAt).Round(time.Millisecond))
}
