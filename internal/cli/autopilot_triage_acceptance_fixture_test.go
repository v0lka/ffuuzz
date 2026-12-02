package cli

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/artifactio"
	"ffuuzz/internal/autopilot"
	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/policy"
	"ffuuzz/internal/autopilot/roles"
	"ffuuzz/internal/db"
	"ffuuzz/internal/engine"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"ffuuzz/internal/traffic"
	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
	"github.com/lib/pq"
	"github.com/rs/zerolog"
)

// The completed Fuzzer result is fixture data. Everything after the pending
// Triage step uses actual SQL stores, evidence capture, artifact verification,
// attempt ownership, application operations and the prepared engine path.
// Only target HTTP responses and the model server are supplied by the tests.
type triageAcceptanceFixture struct {
	service      *autopilot.TaskService
	store        *db.AutopilotStore
	database     *db.Database
	ops          *operations.Service
	campaigns    *db.CampaignStore
	task         string
	step         string
	campaign     string
	finding      string
	originalRun  string
	run          string
	evidence     string
	constraints  string
	sourceRef    string
	artifactPath string
	sends        atomic.Int64
	transport    func(*http.Request) (*http.Response, error)
}

func newTriageAcceptanceFixture(t *testing.T) *triageAcceptanceFixture {
	t.Helper()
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
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	admin, err := sqlx.ConnectContext(ctx, "postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := admin.Close(); err != nil {
			t.Error(err)
		}
	})
	schema := "triage84_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := admin.ExecContext(ctx, "CREATE SCHEMA "+pq.QuoteIdentifier(schema)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := admin.ExecContext(cleanup, "DROP SCHEMA "+pq.QuoteIdentifier(schema)+" CASCADE"); err != nil {
			t.Error(err)
		}
	})
	query := parsed.Query()
	query.Set("search_path", schema)
	parsed.RawQuery = query.Encode()
	database, err := db.Open(parsed.String(), zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := database.Close(); err != nil {
			t.Error(err)
		}
	})
	f := &triageAcceptanceFixture{database: database, store: db.NewAutopilotStore(database.DB)}
	f.service, err = autopilot.New(f.store, func(context.Context) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := f.service.Close(cleanup); err != nil {
			t.Error("Triage task service did not drain", err)
		}
	})
	f.campaigns = db.NewCampaignStore(database.DB, zerolog.Nop())
	findings, artifacts := database.NewFindingStore(zerolog.Nop()), db.NewArtifactStore(database.DB, zerolog.Nop())
	f.campaign, f.finding = uuid.NewString(), uuid.NewString()
	artifactID, now := uuid.NewString(), time.Now().UTC()
	campaign := model.Campaign{ID: f.campaign, Name: "whole-role Triage fixture", Status: model.CampaignCreated, CreatedAt: now, UpdatedAt: now, RecordingIDs: []string{}, Config: model.CampaignConfig{Limits: model.CampaignLimits{Workers: 1, MaxTests: 1, ReqTimeoutMs: 1000}}}
	if err := f.campaigns.Create(ctx, campaign); err != nil {
		t.Fatal(err)
	}
	startRun := func() model.CampaignRun {
		t.Helper()
		current, err := f.campaigns.GetByID(ctx, f.campaign)
		if err != nil {
			t.Fatal(err)
		}
		run := model.CampaignRun{ID: uuid.NewString(), CampaignID: f.campaign, CreatedAt: now, Seed: 1, ConfigVersion: model.CampaignRunConfigVersion, AlgorithmVersion: model.CampaignRunAlgorithmVersion, Config: campaign.Config, RecordingIDs: []string{}}
		if err := f.campaigns.BeginRun(ctx, current, run); err != nil {
			t.Fatal(err)
		}
		if ok, err := f.campaigns.UpdateStatus(ctx, f.campaign, model.CampaignStarting, model.CampaignRunning); err != nil || !ok {
			t.Fatal("fixture run start", ok, err)
		}
		return run
	}
	finishRun := func(run model.CampaignRun) {
		t.Helper()
		if err := f.campaigns.CompleteRun(ctx, run.ID, model.CampaignFinished, model.ExecutionStats{Available: true}, string(model.RunCompleted)); err != nil {
			t.Fatal(err)
		}
	}
	original := startRun()
	f.originalRun = original.ID
	control := model.RecordingSession{ID: uuid.NewString(), SchemaVersion: 1, Kind: model.RecordingIndependent, EntryCount: 1, Entries: []model.Exchange{{RequestID: "saved-request", Request: model.RequestData{Method: "GET", Path: "/fixture"}, Response: model.ResponseData{Status: 200, BodyB64: base64.StdEncoding.EncodeToString([]byte("PRIVATE_CONTROL_RESPONSE"))}}}}
	candidate := control
	candidate.Entries = append([]model.Exchange(nil), control.Entries...)
	candidate.Entries[0].Request.Query = "trigger"
	candidate.Entries[0].Response.Status = 500
	candidate.Entries[0].Response.BodyB64 = base64.StdEncoding.EncodeToString([]byte("PRIVATE_CANDIDATE_RESPONSE"))
	index := 0
	data := rolePipelineJSON(t, model.ArtifactPayload{SchemaVersion: 2, FindingID: f.finding, CampaignID: f.campaign, RunID: original.ID, Target: model.TargetURL{BaseURL: "http://fixture.invalid"}, Session: candidate, ServerErrorControlSession: &control, MatchedExchangeIndex: &index, FailureCriterion: model.FailureCriterion{Type: model.FindingServerError, TimeoutMs: 10000, HTTPStatus: 500}, MutationSeed: 9007199254740993})
	root, relative := t.TempDir(), "saved/private-evidence.json"
	if err := artifactio.Write(ctx, root, relative, data); err != nil {
		t.Fatal(err)
	}
	f.artifactPath = filepath.Join(root, relative)
	finding := model.Finding{ID: f.finding, CampaignID: f.campaign, Type: model.FindingServerError, Status: model.FindingUnconfirmed, Signature: "PRIVATE_FINDING_SIGNATURE", CreatedAt: now, Method: "GET", Endpoint: "/PRIVATE_ENDPOINT", ArtifactID: artifactID, Severity: model.SeverityMedium}
	artifact := model.Artifact{ID: artifactID, FindingID: f.finding, FilePath: relative, CreatedAt: now, SizeBytes: int64(len(data)), State: "PENDING"}
	if err := findings.CreateWithArtifact(ctx, finding, artifact); err != nil {
		t.Fatal(err)
	}
	artifact.State, artifact.SHA256 = "READY", fuzzerSHA(data)
	if err := artifacts.SetPublication(ctx, artifact); err != nil {
		t.Fatal(err)
	}
	finishRun(original)
	selected := startRun()
	f.run = selected.ID
	if err := findings.ObserveRunFinding(ctx, selected.ID, f.campaign, finding.Signature); err != nil {
		t.Fatal(err)
	}
	finishRun(selected)
	f.transport = func(request *http.Request) (*http.Response, error) {
		status := http.StatusOK
		if request.URL.RawQuery == "trigger" {
			status = http.StatusInternalServerError
		}
		return attemptE2EResponse(request, status), nil
	}
	global := traffic.New(2, 1000000)
	runner := engine.NewEngine(nil, nil, nil, nil, "/PRIVATE_UNUSED_ARTIFACTS", zerolog.Nop(), engine.WithReplayClient(&http.Client{Transport: attemptE2ETransport(func(request *http.Request) (*http.Response, error) {
		f.sends.Add(1)
		return f.transport(request)
	})}), engine.WithTrafficController(global))
	f.ops, err = operations.New(operations.Config{Findings: findings, Artifacts: artifacts, Runs: f.campaigns, Campaigns: f.campaigns, ArtifactDir: root, Ledger: db.NewOperationStore(database.DB), PreparedReproduction: runner})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		// Cancel service-owned work before waiting on its downstream consumers.
		f.service.BeginShutdown()
		if err := f.ops.Close(cleanup); err != nil {
			t.Error("Triage operations did not drain", err)
		}
		if err := runner.StopAll(cleanup); err != nil {
			t.Error("Triage prepared engine did not drain", err)
		}
		if err := global.Close(cleanup); err != nil {
			t.Error(err)
		}
		if err := f.service.Close(cleanup); err != nil {
			t.Error("Triage task service did not drain", err)
		}
	})
	created, err := f.service.Create(ctx, autopilot.CreateRequest{Key: uuid.NewString(), Goal: "Verify selected historical evidence", BackendID: "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	f.task, f.step, f.constraints, f.sourceRef = created.TaskID, uuid.NewString(), uuid.NewString(), uuid.NewString()
	inputID, fuzzerStep, startOp, actionID := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	scope := rolePipelineJSON(t, map[string]any{"schema_version": 1, "targets": []any{map[string]any{"origin": "http://fixture.invalid", "allow_paths": []string{"/"}, "exclude_paths": []string{}, "methods": []string{"GET"}}}, "credentials": []any{}, "tools": map[string][]string{"planner": policy.ToolNames("planner"), "triage": policy.ToolNames("triage")}, "redirects": "none"})
	for _, snapshot := range []contract.Snapshot{{ID: f.constraints, TaskID: f.task, Kind: "constraints", Content: scope, ExpiresAt: now.Add(time.Hour)}, {ID: inputID, TaskID: f.task, Kind: "input", Content: []byte(`{"selected":"fixture input"}`), ExpiresAt: now.Add(time.Hour)}} {
		if err := f.service.PutSnapshot(ctx, snapshot); err != nil {
			t.Fatal(err)
		}
	}
	view, err := f.service.Get(ctx, f.task)
	if err != nil {
		t.Fatal(err)
	}
	doc := view.Document
	sourceInput := roles.Input{SchemaVersion: 1, TaskID: f.task, StepID: fuzzerStep, RoleID: "fuzzer", PlanVersion: 1, Objective: "Fixture run", ConstraintsRef: f.constraints, Input: roles.RoleInput{Sources: []roles.Source{{Kind: "snapshot", ID: inputID}}, CompletionCondition: "run_terminal"}}
	sourceRaw := rolePipelineJSON(t, sourceInput)
	sourceResult := contract.RoleResult{SchemaVersion: 1, Outcome: "ready", Summary: "Selected fixture run finished", Data: rolePipelineJSON(t, roles.FuzzerData{OperationRefs: []string{startOp}, CampaignRefs: []string{f.campaign}, RunRefs: []string{selected.ID}, StatisticsRefs: []string{selected.ID}, FindingRefs: []string{f.finding}, CompletionCondition: "run_terminal"}), Limitations: []string{}, Questions: []string{}}
	doc.Steps[fuzzerStep] = contract.Step{ID: fuzzerStep, Role: "fuzzer", Objective: "Fixture run", Input: rolePipelineJSON(t, contract.PlanStepInput{InputSources: []contract.InputBinding{{Kind: "snapshot", ID: inputID}}, CompletionCondition: "run_terminal"}), DependsOn: []string{}, Status: "completed"}
	doc.Steps[f.step] = contract.Step{ID: f.step, Role: "triage", Objective: "Verify selected evidence", Input: rolePipelineJSON(t, contract.PlanStepInput{InputSources: []contract.InputBinding{{Kind: "step_result", StepID: fuzzerStep}}}), DependsOn: []string{fuzzerStep}, Required: true, Status: "pending"}
	doc.Plans = []contract.Plan{{Version: 1, ConstraintsRef: f.constraints, InputVersion: 1, Steps: []contract.Step{doc.Steps[fuzzerStep], doc.Steps[f.step]}}}
	doc.Delegations[f.sourceRef] = contract.Delegation{ID: f.sourceRef, StepID: fuzzerStep, PlanVersion: 1, Epoch: f.service.Epoch(), Status: "completed", Result: &sourceResult, Execution: &contract.DelegationExecution{RoleID: "fuzzer", Input: sourceRaw, InputSHA256: fuzzerSHA(sourceRaw)}}
	doc.Actions[actionID] = contract.Action{ID: actionID, StepID: fuzzerStep, Kind: "campaign_start", Status: "completed"}
	for _, resource := range []contract.Resource{{ID: uuid.NewString(), ActionID: actionID, Kind: "run", ResourceID: f.campaign, RunID: selected.ID, Status: "terminal"}, {ID: uuid.NewString(), ActionID: actionID, Kind: "operation", ResourceID: startOp, Status: "terminal"}} {
		doc.Resources[resource.ID] = resource
	}
	doc.FuzzerSteps = map[string]contract.FuzzerStep{fuzzerStep: {StepID: fuzzerStep, CampaignID: f.campaign, RunID: selected.ID, StartOperationID: startOp, RunStatus: "FINISHED"}}
	doc.Task.Limits = contract.DefaultLimits()
	doc.Task.Limits.DurationSeconds, doc.Task.Limits.Rate = 600, 1000
	doc.Task.State, doc.Task.PlanVersion, doc.Task.ConstraintsRef, doc.Task.ApprovedConstraintsRef, doc.Task.StartedAt, doc.Task.DeadlineAt = contract.Running, 1, f.constraints, f.constraints, now, now.Add(10*time.Minute)
	doc.Task.InputRefs = []string{inputID}
	doc.Task.Revision++
	doc.LastSeq++
	receipt := contract.Receipt{TaskID: f.task, KeyHash: uuid.NewString(), Fingerprint: uuid.NewString(), Kind: "test_fixture", EntityID: f.step, Revision: doc.Task.Revision, Seq: doc.LastSeq}
	doc.Receipts[receipt.KeyHash] = receipt
	if _, err := f.store.Save(ctx, contract.Write{Document: doc, ExpectedRevision: view.Document.Task.Revision, Receipt: receipt}); err != nil {
		t.Fatal(err)
	}
	binding := autopilot.RoleBinding{TaskID: f.task, StepID: f.step, PlanVersion: 1, Input: roles.Input{ConstraintsRef: f.constraints}}
	bundleID := triageBundleID(binding, []triageEvidenceRun{{SourceRef: f.sourceRef, CampaignRef: f.campaign, RunRef: selected.ID}})
	f.evidence = uuid.NewSHA1(uuid.MustParse(bundleID), []byte(f.finding)).String()
	return f
}

func (f *triageAcceptanceFixture) command(t *testing.T, key string) autopilot.Command {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	view, err := f.service.Get(ctx, f.task)
	if err != nil {
		t.Fatal(err)
	}
	return autopilot.Command{TaskID: f.task, Key: key, ExpectedRevision: view.Document.Task.Revision}
}
