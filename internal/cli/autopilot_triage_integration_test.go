package cli

import (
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
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/autopilot"
	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/policy"
	"ffuuzz/internal/autopilot/roles"
	"ffuuzz/internal/config"
	"ffuuzz/internal/db"
	"ffuuzz/internal/llm"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

// The persisted Fuzzer result is fixture data. Triage uses the real SQL reads,
// application evidence projection, immutable task snapshots and native SDK.
func TestLiveAutopilotPlannerTriageReadsImmutableEvidenceWithoutTargetWork(t *testing.T) {
	dsn := os.Getenv("FFUUZZ_FIX_TEST_DSN")
	if dsn == "" {
		if os.Getenv("FFUUZZ_REQUIRE_DB_TESTS") == "1" {
			t.Fatal("disposable PostgreSQL configuration required")
		}
		t.Skip("disposable PostgreSQL required")
	}
	parsed, err := url.Parse(dsn)
	if err != nil || parsed.Hostname() != "127.0.0.1" || parsed.Path != "/ffuuzz_fixes_acceptance" {
		t.Fatal("dedicated local acceptance database required")
	}
	database, err := db.Open(dsn, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := database.Close(); err != nil {
			t.Error(err)
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	taskStore := db.NewAutopilotStore(database.DB)
	service, err := autopilot.New(taskStore, func(context.Context) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := service.Close(context.Background()); err != nil {
			t.Error(err)
		}
	}()
	campaigns, findings, artifacts := db.NewCampaignStore(database.DB, zerolog.Nop()), database.NewFindingStore(zerolog.Nop()), db.NewArtifactStore(database.DB, zerolog.Nop())
	root := t.TempDir()
	ops, err := operations.New(operations.Config{Findings: findings, Artifacts: artifacts, Runs: campaigns, Campaigns: campaigns, ArtifactDir: root, Ledger: db.NewOperationStore(database.DB)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := ops.Close(context.Background()); err != nil {
			t.Error(err)
		}
	}()
	campaignID, findingID, artifactID := uuid.NewString(), uuid.NewString(), uuid.NewString()
	now := time.Now().UTC()
	campaign := model.Campaign{ID: campaignID, Name: "read-only Triage fixture", Status: model.CampaignCreated, CreatedAt: now, UpdatedAt: now, RecordingIDs: []string{}, Config: model.CampaignConfig{Limits: model.CampaignLimits{Workers: 1, MaxTests: 1, ReqTimeoutMs: 1000}}}
	if err := campaigns.Create(ctx, campaign); err != nil {
		t.Fatal(err)
	}
	var taskID string
	t.Cleanup(func() {
		for _, cleanup := range []struct{ query, id string }{{`DELETE FROM findings WHERE campaign_id=$1`, campaignID}, {`DELETE FROM campaigns WHERE id=$1`, campaignID}, {`DELETE FROM autopilot_tasks WHERE id=$1`, taskID}} {
			if cleanup.id != "" {
				if _, err := database.DB.Exec(cleanup.query, cleanup.id); err != nil {
					t.Error(err)
				}
			}
		}
	})
	startRun := func() model.CampaignRun {
		t.Helper()
		current, err := campaigns.GetByID(ctx, campaignID)
		if err != nil {
			t.Fatal(err)
		}
		run := model.CampaignRun{ID: uuid.NewString(), CampaignID: campaignID, CreatedAt: now, Seed: 1, ConfigVersion: model.CampaignRunConfigVersion, AlgorithmVersion: model.CampaignRunAlgorithmVersion, Config: campaign.Config, RecordingIDs: []string{}}
		if err := campaigns.BeginRun(ctx, current, run); err != nil {
			t.Fatal(err)
		}
		if ok, err := campaigns.UpdateStatus(ctx, campaignID, model.CampaignStarting, model.CampaignRunning); err != nil || !ok {
			t.Fatal("fixture run start", ok, err)
		}
		return run
	}
	finishRun := func(run model.CampaignRun) {
		t.Helper()
		if err := campaigns.CompleteRun(ctx, run.ID, model.CampaignFinished, model.ExecutionStats{Available: true}, string(model.RunCompleted)); err != nil {
			t.Fatal(err)
		}
	}
	originalRun := startRun()
	index := 0
	payload := model.ArtifactPayload{SchemaVersion: 2, FindingID: findingID, CampaignID: campaignID, RunID: originalRun.ID, MatchedExchangeIndex: &index, Session: model.RecordingSession{ID: uuid.NewString(), SchemaVersion: 1, Kind: model.RecordingIndependent, Entries: []model.Exchange{{Request: model.RequestData{Method: "GET", Path: "/PRIVATE_SOURCE_PATH", Query: "value=PRIVATE_QUERY", Headers: map[string][]string{"Authorization": {"PRIVATE_HEADER"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte("PRIVATE_BODY"))}, Response: model.ResponseData{Status: 500, BodyB64: base64.StdEncoding.EncodeToString([]byte("PRIVATE_RESPONSE"))}}}}}
	data := rolePipelineJSON(t, payload)
	artifactPath := filepath.Join(root, "private-evidence.json")
	if err := os.WriteFile(artifactPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	finding := model.Finding{ID: findingID, CampaignID: campaignID, Type: model.FindingServerError, Status: model.FindingUnconfirmed, Signature: "read-only-fixture", CreatedAt: now, Method: "GET", Endpoint: "/PRIVATE_ENDPOINT", ArtifactID: artifactID, Severity: model.SeverityMedium}
	artifact := model.Artifact{ID: artifactID, FindingID: findingID, FilePath: "private-evidence.json", CreatedAt: now, SizeBytes: int64(len(data)), State: "PENDING"}
	if err := findings.CreateWithArtifact(ctx, finding, artifact); err != nil {
		t.Fatal(err)
	}
	artifact.State, artifact.SHA256 = "READY", fuzzerSHA(data)
	if err := artifacts.SetPublication(ctx, artifact); err != nil {
		t.Fatal(err)
	}
	finishRun(originalRun)
	selectedRun := startRun()
	if err := findings.ObserveRunFinding(ctx, selectedRun.ID, campaignID, finding.Signature); err != nil {
		t.Fatal(err)
	}
	finishRun(selectedRun)
	created, err := service.Create(ctx, autopilot.CreateRequest{Key: uuid.NewString(), Goal: "Read selected historical evidence", BackendID: "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	taskID = created.TaskID
	constraints, fuzzerStep, triageStep, sourceRef, startOp, actionID := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	scope := rolePipelineJSON(t, map[string]any{"schema_version": 1, "targets": []any{map[string]any{"origin": "http://fixture.invalid", "allow_paths": []string{"/"}, "exclude_paths": []string{}, "methods": []string{"GET"}}}, "credentials": []any{}, "tools": map[string][]string{"planner": policy.ToolNames("planner"), "triage": {"list_findings", "get_finding_detail", "get_finding_evidence"}}, "redirects": "none"})
	if err := service.PutSnapshot(ctx, contract.Snapshot{ID: constraints, TaskID: taskID, Kind: "constraints", Content: scope, ExpiresAt: now.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	inputID := uuid.NewString()
	if err := service.PutSnapshot(ctx, contract.Snapshot{ID: inputID, TaskID: taskID, Kind: "input", Content: []byte(`{"selected":"fixture input"}`), ExpiresAt: now.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	view, err := service.Get(ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	doc := view.Document
	sourceInput := roles.Input{SchemaVersion: 1, TaskID: taskID, StepID: fuzzerStep, RoleID: "fuzzer", PlanVersion: 1, Objective: "Fixture run", ConstraintsRef: constraints, Input: roles.RoleInput{Sources: []roles.Source{{Kind: "snapshot", ID: inputID}}, CompletionCondition: "run_terminal"}}
	sourceRaw := rolePipelineJSON(t, sourceInput)
	sourceResult := contract.RoleResult{SchemaVersion: 1, Outcome: "ready", Summary: "Selected fixture run finished", Data: rolePipelineJSON(t, roles.FuzzerData{OperationRefs: []string{startOp}, CampaignRefs: []string{campaignID}, RunRefs: []string{selectedRun.ID}, StatisticsRefs: []string{selectedRun.ID}, FindingRefs: []string{findingID}, CompletionCondition: "run_terminal"}), Limitations: []string{}, Questions: []string{}}
	step := contract.Step{ID: triageStep, Role: "triage", Objective: "Interpret selected evidence only", Input: rolePipelineJSON(t, contract.PlanStepInput{InputSources: []contract.InputBinding{{Kind: "step_result", StepID: fuzzerStep}}}), DependsOn: []string{fuzzerStep}, Required: true, Status: "pending"}
	doc.Steps[fuzzerStep] = contract.Step{ID: fuzzerStep, Role: "fuzzer", Objective: "Fixture run", Input: rolePipelineJSON(t, contract.PlanStepInput{InputSources: []contract.InputBinding{{Kind: "snapshot", ID: inputID}}, CompletionCondition: "run_terminal"}), DependsOn: []string{}, Status: "completed"}
	doc.Steps[triageStep] = step
	doc.Plans = []contract.Plan{{Version: 1, ConstraintsRef: constraints, InputVersion: 1, Steps: []contract.Step{doc.Steps[fuzzerStep], step}}}
	doc.Delegations[sourceRef] = contract.Delegation{ID: sourceRef, StepID: fuzzerStep, PlanVersion: 1, Epoch: service.Epoch(), Status: "completed", Result: &sourceResult, Execution: &contract.DelegationExecution{RoleID: "fuzzer", Input: sourceRaw, InputSHA256: fuzzerSHA(sourceRaw)}}
	doc.Actions[actionID] = contract.Action{ID: actionID, StepID: fuzzerStep, Kind: "campaign_start", Status: "completed"}
	runLink, operationLink := uuid.NewString(), uuid.NewString()
	doc.Resources[runLink] = contract.Resource{ID: runLink, ActionID: actionID, Kind: "run", ResourceID: campaignID, RunID: selectedRun.ID, Status: "terminal"}
	doc.Resources[operationLink] = contract.Resource{ID: operationLink, ActionID: actionID, Kind: "operation", ResourceID: startOp, Status: "terminal"}
	doc.FuzzerSteps = map[string]contract.FuzzerStep{fuzzerStep: {StepID: fuzzerStep, CampaignID: campaignID, RunID: selectedRun.ID, StartOperationID: startOp, RunStatus: "FINISHED"}}
	doc.Task.State, doc.Task.PlanVersion, doc.Task.ConstraintsRef, doc.Task.ApprovedConstraintsRef, doc.Task.StartedAt, doc.Task.DeadlineAt = contract.Running, 1, constraints, constraints, now, now.Add(time.Minute)
	doc.Task.InputRefs = []string{inputID}
	doc.Task.Revision++
	doc.LastSeq++
	receipt := contract.Receipt{TaskID: taskID, KeyHash: uuid.NewString(), Fingerprint: uuid.NewString(), Kind: "test_fixture", EntityID: triageStep, Revision: doc.Task.Revision, Seq: doc.LastSeq}
	doc.Receipts[receipt.KeyHash] = receipt
	if _, err := taskStore.Save(ctx, contract.Write{Document: doc, ExpectedRevision: view.Document.Task.Revision, Receipt: receipt}); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	modelServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		for _, private := range []string{"PRIVATE_", artifactPath, "private-evidence.json"} {
			if strings.Contains(string(raw), private) {
				t.Error("private source reached model")
			}
		}
		call := calls.Add(1)
		name := "finish"
		var args json.RawMessage
		switch call {
		case 1:
			name, args = "delegate_role", rolePipelineJSON(t, map[string]any{"plan_version": 1, "step_id": triageStep})
		case 2:
			for _, active := range []string{"reproduce_finding", "stop_reproduction", "start_campaign"} {
				if strings.Contains(string(raw), `"name":"`+active+`"`) {
					t.Error("active tool advertised")
				}
			}
			name, args = "list_findings", json.RawMessage(`{}`)
		case 3:
			// The snapshot has already captured exact SQL associations and bytes.
			if _, err := database.DB.ExecContext(r.Context(), `DELETE FROM findings WHERE id=$1`, findingID); err != nil {
				t.Error(err)
			}
			if err := os.Remove(artifactPath); err != nil {
				t.Error(err)
			}
			name, args = "get_finding_detail", rolePipelineJSON(t, map[string]string{"finding_ref": findingID})
		case 4:
			name, args = "get_finding_evidence", rolePipelineJSON(t, map[string]string{"finding_ref": findingID})
		case 5:
			binding := autopilot.RoleBinding{TaskID: taskID, StepID: triageStep, PlanVersion: 1, Input: roles.Input{ConstraintsRef: constraints}}
			bundleID := triageBundleID(binding, []triageEvidenceRun{{SourceRef: sourceRef, CampaignRef: campaignID, RunRef: selectedRun.ID}})
			evidenceRef := uuid.NewSHA1(uuid.MustParse(bundleID), []byte(findingID)).String()
			if !strings.Contains(string(raw), originalRun.ID) || !strings.Contains(string(raw), selectedRun.ID) || !strings.Contains(string(raw), evidenceRef) {
				t.Error("exact historical/occurrence provenance missing")
			}
			result := contract.RoleResult{SchemaVersion: 1, Outcome: "ready", Summary: "Selected historical evidence reviewed", Data: rolePipelineJSON(t, roles.TriageData{FindingRefs: []string{findingID}, EvidenceRefs: []string{evidenceRef}, AttemptRefs: []string{}, Assessments: []roles.Assessment{{FindingRef: findingID, EvidenceRefs: []string{evidenceRef}, Interpretation: "Historical candidate observation; no new verification was requested."}}}), Limitations: []string{}, Questions: []string{}}
			args = rolePipelineJSON(t, result)
		case 6:
			name, args = "get_step_result", rolePipelineJSON(t, map[string]string{"step_id": triageStep})
		case 7:
			args = rolePipelineJSON(t, map[string]string{"answer": "Selected evidence reviewed; task remains running."})
		default:
			t.Error("unexpected inference retry")
			w.WriteHeader(500)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{"model": "triage-fixture", "choices": []any{map[string]any{"finish_reason": "tool_calls", "message": map[string]any{"role": "assistant", "content": "", "tool_calls": []any{map[string]any{"id": fmt.Sprintf("triage-%d", call), "type": "function", "function": map[string]any{"name": name, "arguments": string(args)}}}}}}, "usage": map[string]int{"prompt_tokens": 100, "completion_tokens": 30}}); err != nil {
			t.Error(err)
		}
	}))
	defer modelServer.Close()
	registry, err := llm.NewRegistry(config.LLMConfig{}, []config.LLMBackendConfig{{ID: "fixture", Config: config.LLMConfig{Enabled: true, Model: "triage-fixture", BaseURL: modelServer.URL + "/v1", MaxTokens: 2048, Timeout: 5 * time.Second}}}, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	ports, err := autopilotRolePorts(service, ops, campaigns)
	if err != nil {
		t.Fatal(err)
	}
	planner, err := autopilotPlanner(service, registry, autopilot.PlannerOptions{ContextTokens: 32768}, ports)
	if err != nil {
		t.Fatal(err)
	}
	request := autopilot.PlannerRequest{TaskID: taskID, Key: "read-triage-evidence"}
	result, err := planner.Run(ctx, request)
	if err != nil || result.Status != "completed" || result.Failure != nil || calls.Load() != 7 {
		t.Fatalf("read-only Triage chain failed: result=%s error=%v calls=%d", rolePipelineJSON(t, result), err, calls.Load())
	}
	if _, err := planner.Run(ctx, request); err != nil || calls.Load() != 7 {
		t.Fatal("duplicate repeated inference", err, calls.Load())
	}
	final, err := service.Get(ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	if final.Document.Task.State != contract.Running || final.Document.Task.Usage.ModelCalls != 7 || final.Document.Task.Usage.TargetAttempts != 0 || len(final.Document.Actions) != 1 || final.Document.Steps[triageStep].Status != "completed" {
		t.Fatal("Triage changed target work or task state")
	}
	var bundles int
	if err := database.DB.GetContext(ctx, &bundles, `SELECT COUNT(*) FROM autopilot_snapshots WHERE task_id=$1 AND kind='triage_evidence'`, taskID); err != nil || bundles != 1 {
		t.Fatal("evidence was not frozen once", bundles, err)
	}
}
