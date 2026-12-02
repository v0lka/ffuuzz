package cli

import (
	"context"
	"errors"
	"net/url"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/autopilot"
	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/policy"
	"ffuuzz/internal/autopilot/roles"
	"ffuuzz/internal/db"
	"ffuuzz/internal/model"
	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
	"github.com/lib/pq"
	"github.com/rs/zerolog"
)

type attemptAcknowledgementStore struct {
	*db.AutopilotStore
	loseNext         atomic.Bool
	loseNextClaim    atomic.Bool
	loseNextTerminal atomic.Bool
	failTerminal     atomic.Bool
	terminalSaves    atomic.Int64
}

func (s *attemptAcknowledgementStore) SaveAttempt(ctx context.Context, write contract.AttemptWrite) (contract.Receipt, error) {
	terminal := write.Attempt.State.Terminal()
	if terminal {
		s.terminalSaves.Add(1)
		if s.failTerminal.Load() {
			return contract.Receipt{}, errors.New("PRIVATE fixture terminal storage unavailable")
		}
	}
	receipt, err := s.AutopilotStore.SaveAttempt(ctx, write)
	if err == nil && write.Create && s.loseNext.Swap(false) {
		return contract.Receipt{}, errors.New("fixture acknowledgement lost after commit")
	}
	if err == nil && write.ExpectedState == contract.AttemptReserved && write.Attempt.State == contract.AttemptRunning && s.loseNextClaim.Swap(false) {
		return contract.Receipt{}, errors.New("PRIVATE fixture claim acknowledgement lost after commit")
	}
	if err == nil && terminal && s.loseNextTerminal.Swap(false) {
		return contract.Receipt{}, errors.New("PRIVATE fixture terminal acknowledgement lost after commit")
	}
	return receipt, err
}

type attemptServiceFixture struct {
	service  *autopilot.TaskService
	store    *attemptAcknowledgementStore
	database *db.Database
	source   contract.AttemptSource
	task     string
	delegate string
}

type attemptServiceFixtureOptions struct {
	artifact      func(contract.AttemptSource) []byte
	artifactRunID string
	limits        *contract.Limits
	authenticated bool
}

// Each metadata test gets its own schema so global recovery/quotas and manual
// queue observations cannot interfere with the rest of the integration suite.
func newAttemptServiceFixture(t *testing.T) attemptServiceFixture {
	t.Helper()
	return newAttemptServiceFixtureWithOptions(t, attemptServiceFixtureOptions{})
}

func newAttemptServiceFixtureWithOptions(t *testing.T, options attemptServiceFixtureOptions) attemptServiceFixture {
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
	admin, err := sqlx.Connect("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := admin.Close(); err != nil {
			t.Error(err)
		}
	})
	schema := "attempt82_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := admin.Exec("CREATE SCHEMA " + pq.QuoteIdentifier(schema)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec("DROP SCHEMA " + pq.QuoteIdentifier(schema) + " CASCADE"); err != nil {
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
	store := &attemptAcknowledgementStore{AutopilotStore: db.NewAutopilotStore(database.DB)}
	service, err := autopilot.New(store, func(context.Context) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := service.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	ctx := context.Background()
	now := time.Now().UTC()
	campaignID, findingID, artifactID := uuid.NewString(), uuid.NewString(), uuid.NewString()
	campaigns := db.NewCampaignStore(database.DB, zerolog.Nop())
	campaign := model.Campaign{ID: campaignID, Name: "attempt metadata fixture", Status: model.CampaignCreated, CreatedAt: now, UpdatedAt: now, RecordingIDs: []string{}, Config: model.CampaignConfig{Limits: model.CampaignLimits{Workers: 1, MaxTests: 1, ReqTimeoutMs: 1000}}}
	if err := campaigns.Create(ctx, campaign); err != nil {
		t.Fatal(err)
	}
	run := model.CampaignRun{ID: uuid.NewString(), CampaignID: campaignID, CreatedAt: now, Seed: 1, ConfigVersion: model.CampaignRunConfigVersion, AlgorithmVersion: model.CampaignRunAlgorithmVersion, Config: campaign.Config, RecordingIDs: []string{}}
	if err := campaigns.BeginRun(ctx, &campaign, run); err != nil {
		t.Fatal(err)
	}
	if ok, err := campaigns.UpdateStatus(ctx, campaignID, model.CampaignStarting, model.CampaignRunning); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if err := database.NewFindingStore(zerolog.Nop()).Create(ctx, model.Finding{ID: findingID, CampaignID: campaignID, Type: model.FindingServerError, Status: model.FindingUnconfirmed, Signature: "metadata-fixture", CreatedAt: now, Method: "GET", Endpoint: "/fixture"}); err != nil {
		t.Fatal(err)
	}
	if err := campaigns.CompleteRun(ctx, run.ID, model.CampaignFinished, model.ExecutionStats{Available: true}, string(model.RunCompleted)); err != nil {
		t.Fatal(err)
	}
	created, err := service.Create(ctx, autopilot.CreateRequest{Key: uuid.NewString(), Goal: "Track attempt metadata", BackendID: "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	task := created.TaskID
	constraints, inputID, fuzzerStep, triageStep, fuzzerDelegate, startOp, startAction := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	credentials := []any{}
	if options.authenticated {
		credentials = append(credentials, map[string]any{"ref": "session", "destinations": []string{"http://fixture.invalid"}, "headers": []string{"authorization", "cookie"}})
	}
	scope := rolePipelineJSON(t, map[string]any{"schema_version": 1, "targets": []any{map[string]any{"origin": "http://fixture.invalid", "allow_paths": []string{"/"}, "exclude_paths": []string{}, "methods": []string{"GET"}}}, "credentials": credentials, "tools": map[string][]string{"triage": policy.ToolNames("triage")}, "redirects": "none"})
	for _, snapshot := range []contract.Snapshot{{ID: constraints, TaskID: task, Kind: "constraints", Content: scope, ExpiresAt: now.Add(time.Hour)}, {ID: inputID, TaskID: task, Kind: "input", Content: []byte(`{"selected":"fixture"}`), ExpiresAt: now.Add(time.Hour)}} {
		if err := service.PutSnapshot(ctx, snapshot); err != nil {
			t.Fatal(err)
		}
	}
	view, err := service.Get(ctx, task)
	if err != nil {
		t.Fatal(err)
	}
	doc := view.Document
	fuzzerInput := roles.Input{SchemaVersion: 1, TaskID: task, PlanVersion: 1, StepID: fuzzerStep, RoleID: "fuzzer", Objective: "Fixture run", ConstraintsRef: constraints, Input: roles.RoleInput{Sources: []roles.Source{{Kind: "snapshot", ID: inputID}}, CompletionCondition: "run_terminal"}}
	fuzzerRaw := rolePipelineJSON(t, fuzzerInput)
	sourceResult := contract.RoleResult{SchemaVersion: 1, Outcome: "ready", Summary: "Fixture run retained", Data: rolePipelineJSON(t, roles.FuzzerData{OperationRefs: []string{startOp}, CampaignRefs: []string{campaignID}, RunRefs: []string{run.ID}, StatisticsRefs: []string{run.ID}, FindingRefs: []string{findingID}, CompletionCondition: "run_terminal"}), Limitations: []string{}, Questions: []string{}}
	doc.Steps[fuzzerStep] = contract.Step{ID: fuzzerStep, Role: "fuzzer", Objective: "Fixture run", Input: rolePipelineJSON(t, contract.PlanStepInput{InputSources: []contract.InputBinding{{Kind: "snapshot", ID: inputID}}, CompletionCondition: "run_terminal"}), DependsOn: []string{}, Status: "completed"}
	doc.Steps[triageStep] = contract.Step{ID: triageStep, Role: "triage", Objective: "Track selected evidence", Input: rolePipelineJSON(t, contract.PlanStepInput{InputSources: []contract.InputBinding{{Kind: "step_result", StepID: fuzzerStep}}}), DependsOn: []string{fuzzerStep}, Status: "pending"}
	doc.Plans = []contract.Plan{{Version: 1, ConstraintsRef: constraints, InputVersion: 1, Steps: []contract.Step{doc.Steps[fuzzerStep], doc.Steps[triageStep]}}}
	doc.Delegations[fuzzerDelegate] = contract.Delegation{ID: fuzzerDelegate, StepID: fuzzerStep, PlanVersion: 1, Epoch: service.Epoch(), Status: "completed", Result: &sourceResult, Execution: &contract.DelegationExecution{RoleID: "fuzzer", Input: fuzzerRaw, InputSHA256: fuzzerSHA(fuzzerRaw)}}
	doc.Actions[startAction] = contract.Action{ID: startAction, StepID: fuzzerStep, Kind: "campaign_start", RequestKey: uuid.NewString(), Status: "completed"}
	for _, resource := range []contract.Resource{{ID: uuid.NewString(), ActionID: startAction, Kind: "run", ResourceID: campaignID, RunID: run.ID, Status: "terminal"}, {ID: uuid.NewString(), ActionID: startAction, Kind: "operation", ResourceID: startOp, Status: "terminal"}} {
		doc.Resources[resource.ID] = resource
	}
	doc.FuzzerSteps = map[string]contract.FuzzerStep{fuzzerStep: {StepID: fuzzerStep, CampaignID: campaignID, RunID: run.ID, StartOperationID: startOp, RunStatus: "FINISHED"}}
	if options.authenticated {
		frozen := doc.FuzzerSteps[fuzzerStep]
		frozen.CredentialRefs = []string{"session"}
		doc.FuzzerSteps[fuzzerStep] = frozen
	}
	doc.Task.State, doc.Task.PlanVersion, doc.Task.ConstraintsRef, doc.Task.ApprovedConstraintsRef, doc.Task.InputRefs, doc.Task.StartedAt, doc.Task.DeadlineAt = contract.Running, 1, constraints, constraints, []string{inputID}, now, now.Add(time.Minute)
	if options.limits != nil {
		doc.Task.Limits = *options.limits
		doc.Task.DeadlineAt = now.Add(time.Duration(options.limits.DurationSeconds) * time.Second)
	}
	doc.Task.Revision++
	doc.LastSeq++
	receipt := contract.Receipt{TaskID: task, KeyHash: uuid.NewString(), Fingerprint: uuid.NewString(), Kind: "test_fixture", EntityID: triageStep, Revision: doc.Task.Revision, Seq: doc.LastSeq}
	doc.Receipts[receipt.KeyHash] = receipt
	if _, err := store.Save(ctx, contract.Write{Document: doc, ExpectedRevision: view.Document.Task.Revision, Receipt: receipt}); err != nil {
		t.Fatal(err)
	}
	triageInput := roles.Input{SchemaVersion: 1, TaskID: task, PlanVersion: 1, StepID: triageStep, RoleID: "triage", Objective: doc.Steps[triageStep].Objective, ConstraintsRef: constraints, Input: roles.RoleInput{Sources: []roles.Source{{Kind: "step_result", ID: fuzzerDelegate}}}}
	triageRaw := rolePipelineJSON(t, triageInput)
	delegated, err := service.AcceptDelegation(ctx, autopilot.AcceptDelegationRequest{Command: autopilot.Command{TaskID: task, Key: "fixture-triage", ExpectedRevision: doc.Task.Revision}, PlanVersion: 1, StepID: triageStep, Execution: &contract.DelegationExecution{ClaimID: uuid.NewString(), RoleID: "triage", ProfileSHA256: strings.Repeat("a", 64), InputSHA256: fuzzerSHA(triageRaw), Input: triageRaw, BackendID: "fixture", ModelIdentity: "openai/fixture"}})
	if err != nil {
		t.Fatal(err)
	}
	snapshotID, evidenceID, artifactSHA := uuid.NewString(), uuid.NewString(), strings.Repeat("b", 64)
	source := contract.AttemptSource{SnapshotID: snapshotID, EvidenceID: evidenceID, FindingID: findingID, CampaignID: campaignID, OccurrenceRunID: run.ID, ArtifactID: artifactID, ArtifactRunID: run.ID, ArtifactSHA256: artifactSHA, ArtifactSizeBytes: 1234}
	if options.artifactRunID != "" {
		source.ArtifactRunID = options.artifactRunID
	}
	if options.artifact != nil {
		data := options.artifact(source)
		source.ArtifactSHA256, source.ArtifactSizeBytes = fuzzerSHA(data), int64(len(data))
	}
	bundle := triageEvidenceBundle{SchemaVersion: 1, TaskID: task, StepID: triageStep, PlanVersion: 1, ConstraintsRef: constraints, Sources: []triageEvidenceRun{{SourceRef: fuzzerDelegate, CampaignRef: campaignID, RunRef: run.ID}}, Input: autopilot.TriageInputInfo{FindingRefs: []string{findingID}, RunRefs: []string{run.ID}}, Findings: []autopilot.TriageFindingDetail{}, Evidence: []autopilot.TriageFindingEvidence{{EvidenceRef: evidenceID, FindingRef: findingID, RunRefs: []string{run.ID}, ArtifactRef: artifactID, ArtifactRunRef: source.ArtifactRunID, ArtifactState: "READY", ArtifactSHA256: source.ArtifactSHA256, ArtifactSizeBytes: source.ArtifactSizeBytes, State: "ready", Payload: []byte(`{"schema_version":3,"state":"ready"}`)}}}
	content := rolePipelineJSON(t, bundle)
	if err := service.PutSnapshot(ctx, contract.Snapshot{ID: snapshotID, TaskID: task, Kind: "triage_evidence", Content: content, ExpiresAt: now.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	source.SnapshotSHA256 = fuzzerSHA(content)
	return attemptServiceFixture{service: service, store: store, database: database, task: task, delegate: delegated.EntityID, source: source}
}

func (f attemptServiceFixture) command(t *testing.T, key string) autopilot.Command {
	t.Helper()
	view, err := f.service.Get(context.Background(), f.task)
	if err != nil {
		t.Fatal(err)
	}
	return autopilot.Command{TaskID: f.task, Key: key, ExpectedRevision: view.Document.Task.Revision}
}

func TestLiveAttemptServiceLostAcknowledgementImmutableHistoryAndCancellation(t *testing.T) {
	f := newAttemptServiceFixture(t)
	ctx := context.Background()
	request := autopilot.ReserveAttemptRequest{Command: f.command(t, "reserve-first"), DelegationID: f.delegate, Source: f.source, Runs: 3}
	f.store.loseNext.Store(true)
	if _, err := f.service.ReserveReproductionAttempt(ctx, request); err == nil {
		t.Fatal("fixture did not lose committed acknowledgement")
	}
	first, err := f.service.ReserveReproductionAttempt(ctx, request)
	if err != nil || first.State != contract.AttemptReserved {
		t.Fatal(first, err)
	}
	again, err := f.service.ReserveReproductionAttempt(ctx, request)
	if err != nil || !reflect.DeepEqual(first, again) {
		t.Fatal("retry changed the accepted identity", again, err)
	}
	changed := request
	changed.Runs++
	if _, err := f.service.ReserveReproductionAttempt(ctx, changed); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("same key changed frozen semantics", err)
	}
	manual := f.database.NewFindingStore(zerolog.Nop())
	if claimed, err := manual.ClaimReproduction(ctx); err != nil || claimed != nil {
		t.Fatal("task metadata entered the manual worker queue", claimed, err)
	}
	if _, err := manual.EnqueueReproduce(ctx, f.source.FindingID, 3); !errors.Is(err, model.ErrReproductionConflict) {
		t.Fatal("manual admission took an owned slot", err)
	}
	if _, err := f.service.GetReproductionAttempt(ctx, uuid.NewString(), first.ID); err == nil {
		t.Fatal("foreign task observed owned history")
	}
	if _, err := f.service.SettleAction(ctx, autopilot.SettleRequest{Command: f.command(t, "premature-action"), EntityID: first.Owner.ActionID, Status: "completed"}); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("nonterminal attempt was hidden by generic settlement", err)
	}
	waitCtx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := f.service.WaitReproductionAttempt(waitCtx, autopilot.WaitAttemptRequest{TaskID: f.task, AttemptID: first.ID, Wait: time.Second}); !errors.Is(err, context.Canceled) {
		t.Fatal("observer cancellation was lost", err)
	}
	observed, err := f.service.GetReproductionAttempt(ctx, f.task, first.ID)
	if err != nil || observed.State != contract.AttemptReserved || observed.CancelRequested {
		t.Fatal("observer changed the attempt", observed, err)
	}
	old, err := f.service.CancelReproductionAttempt(ctx, autopilot.AttemptRequest{Command: f.command(t, "cancel-first"), AttemptID: first.ID})
	if err != nil || old.State != contract.AttemptCancelled || old.Result.Verdict != "unknown" {
		t.Fatal(old, err)
	}
	second, err := f.service.ReserveReproductionAttempt(ctx, autopilot.ReserveAttemptRequest{Command: f.command(t, "reserve-second"), DelegationID: f.delegate, Source: f.source, Runs: 3})
	if err != nil || second.ID == first.ID {
		t.Fatal("new attempt overwrote old identity", second, err)
	}
	second, err = f.service.ClaimReproductionAttempt(ctx, autopilot.AttemptRequest{Command: f.command(t, "claim-second"), AttemptID: second.ID})
	if err != nil || second.ClaimID == "" {
		t.Fatal(second, err)
	}
	second, err = f.service.CancelReproductionAttempt(ctx, autopilot.AttemptRequest{Command: f.command(t, "cancel-second"), AttemptID: second.ID})
	if err != nil || second.State != contract.AttemptRunning || !second.CancelRequested || second.Result.Verdict != "unknown" {
		t.Fatal("claimed cancellation pretended completion", second, err)
	}
	completion := autopilot.CompleteAttemptRequest{AttemptRequest: autopilot.AttemptRequest{Command: f.command(t, "complete-second"), AttemptID: second.ID}, ClaimID: second.ClaimID, State: contract.AttemptCancelled, Result: contract.AttemptResult{Verdict: "unknown", CompletionReason: "cancelled", Runs: 3}}
	finished, err := f.service.CompleteReproductionAttempt(ctx, completion)
	if err != nil || finished.State != contract.AttemptCancelled {
		t.Fatal(finished, err)
	}
	completion.Command = f.command(t, "rewrite-terminal")
	completion.State, completion.Result.CompletionReason = contract.AttemptFailed, "failed"
	if _, err := f.service.CompleteReproductionAttempt(ctx, completion); err == nil {
		t.Fatal("terminal history was rewritten")
	}
	if _, err := f.database.DB.ExecContext(ctx, `DELETE FROM findings WHERE id=$1`, f.source.FindingID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.DB.ExecContext(ctx, `DELETE FROM campaigns WHERE id=$1`, f.source.CampaignID); err != nil {
		t.Fatal(err)
	}
	history, err := f.service.ListReproductionAttempts(ctx, f.task, 32, 0)
	if err != nil || len(history) != 2 {
		t.Fatal(history, err)
	}
	retained, err := f.service.GetReproductionAttempt(ctx, f.task, first.ID)
	if err != nil || !reflect.DeepEqual(old, retained) {
		t.Fatal("source deletion or later attempt changed old history", retained, err)
	}
	view, err := f.service.Get(ctx, f.task)
	if err != nil || view.Document.Task.Usage.TargetAttempts != 0 {
		t.Fatal("metadata bookkeeping dispatched target work", err)
	}
}

func TestLiveAttemptServiceStopAndRecoveryKeepExactIdentities(t *testing.T) {
	for _, mode := range []string{"stop", "recovery"} {
		t.Run(mode, func(t *testing.T) {
			f := newAttemptServiceFixture(t)
			ctx := context.Background()
			request := autopilot.ReserveAttemptRequest{Command: f.command(t, "reserve"), DelegationID: f.delegate, Source: f.source, Runs: 3}
			first, err := f.service.ReserveReproductionAttempt(ctx, request)
			if err != nil {
				t.Fatal(err)
			}
			reader := f.service
			want := contract.AttemptCancelled
			if mode == "stop" {
				stopped, err := f.service.Stop(ctx, f.command(t, "stop"))
				if err != nil || !stopped.Accepted {
					t.Fatal(stopped, err)
				}
			} else {
				if _, err := f.service.ClaimReproductionAttempt(ctx, autopilot.AttemptRequest{Command: f.command(t, "claim"), AttemptID: first.ID}); err != nil {
					t.Fatal(err)
				}
				reader, err = autopilot.New(f.store, func(context.Context) error { return nil })
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := reader.Close(context.Background()); err != nil {
						t.Error(err)
					}
				})
				if err := reader.Recover(ctx); err != nil {
					t.Fatal(err)
				}
				want = contract.AttemptInterrupted
			}
			retained, err := reader.GetReproductionAttempt(ctx, f.task, first.ID)
			if err != nil || retained.State != want || retained.Result.Verdict != "unknown" || retained.Owner != first.Owner || retained.Source != first.Source {
				t.Fatal("control changed identity or invented a verdict", retained, err)
			}
			again, err := reader.ReserveReproductionAttempt(ctx, request)
			if err != nil || !reflect.DeepEqual(again, retained) {
				t.Fatal("retry after control allocated another attempt", again, err)
			}
			rows, err := reader.ListReproductionAttempts(ctx, f.task, 32, 0)
			if err != nil || len(rows) != 1 {
				t.Fatal(rows, err)
			}
			var manualStatus string
			if err := f.database.DB.GetContext(ctx, &manualStatus, `SELECT COALESCE(reproduce_status,'') FROM findings WHERE id=$1`, f.source.FindingID); err != nil || manualStatus != "" {
				t.Fatal("control queued a legacy worker", manualStatus, err)
			}
		})
	}
}
