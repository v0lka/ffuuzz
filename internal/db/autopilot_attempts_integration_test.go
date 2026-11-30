package db

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
	"ffuuzz/internal/model"
	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
	"github.com/rs/zerolog"
)

type attemptDBFixture struct {
	db       *Database
	store    *AutopilotStore
	findings *FindingStore
	initial  contract.Write
	attempt  contract.ReproductionAttempt
}

func attemptJSON(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func newAttemptDBFixture(t *testing.T, partitioned bool) attemptDBFixture {
	t.Helper()
	pool, err := sqlx.Connect("postgres", migrationFixture(t, 46))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	database := &Database{DB: pool, logger: zerolog.Nop()}
	if partitioned {
		if err := database.SetFindingsPartitioning(context.Background(), true); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	store, findings := NewAutopilotStore(pool), NewFindingStore(pool, zerolog.Nop())
	w := autopilotCreateWrite(uuid.NewString(), "attempt-epoch")
	w.Document.Task.State, w.Document.Task.PlanVersion = contract.Running, 1
	w.Document.Task.StartedAt, w.Document.Task.DeadlineAt = time.Now().UTC(), time.Now().Add(time.Hour).UTC()
	w.Document.Task.ApprovedConstraintsRef = uuid.NewString()
	triageStep, triageDelegation, fuzzerStep, fuzzerDelegation := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	campaign, run, finding := uuid.NewString(), uuid.NewString(), uuid.NewString()
	w.Document.Steps[triageStep] = contract.Step{ID: triageStep, Role: "triage", Status: "running"}
	w.Document.Steps[fuzzerStep] = contract.Step{ID: fuzzerStep, Role: "fuzzer", Status: "completed"}
	input := attemptJSON(t, roles.Input{SchemaVersion: 1, TaskID: w.Document.Task.ID, PlanVersion: 1, StepID: triageStep, RoleID: "triage", Objective: "Review the selected fixture", ConstraintsRef: w.Document.Task.ApprovedConstraintsRef, Input: roles.RoleInput{Sources: []roles.Source{{Kind: "step_result", ID: fuzzerDelegation}}}})
	inputSHA := sha256.Sum256(input)
	w.Document.Delegations[triageDelegation] = contract.Delegation{ID: triageDelegation, StepID: triageStep, PlanVersion: 1, Epoch: w.Document.Task.Epoch, Status: "running", Execution: &contract.DelegationExecution{RoleID: "triage", Input: input, InputSHA256: hex.EncodeToString(inputSHA[:])}}
	fuzzerResult := attemptJSON(t, roles.FuzzerData{OperationRefs: []string{uuid.NewString()}, CampaignRefs: []string{campaign}, RunRefs: []string{run}, StatisticsRefs: []string{run}, FindingRefs: []string{finding}, CompletionCondition: "run_terminal"})
	w.Document.Delegations[fuzzerDelegation] = contract.Delegation{ID: fuzzerDelegation, StepID: fuzzerStep, PlanVersion: 1, Epoch: w.Document.Task.Epoch, Status: "completed", Execution: &contract.DelegationExecution{RoleID: "fuzzer"}, Result: &contract.RoleResult{Data: fuzzerResult}}
	w.Document.FuzzerSteps = map[string]contract.FuzzerStep{fuzzerStep: {StepID: fuzzerStep, CampaignID: campaign, RunID: run}}
	if _, err := store.Save(ctx, w); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(`INSERT INTO campaigns(id,name) VALUES($1,'attempt ledger fixture')`, campaign); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(`INSERT INTO campaign_runs(id,campaign_id,status,created_at,seed,config_version,algorithm_version,config,recording_ids) VALUES($1,$2,'FINISHED',now(),1,1,'fixture/1','{}','[]')`, run, campaign); err != nil {
		t.Fatal(err)
	}
	if err := findings.Create(ctx, model.Finding{ID: finding, CampaignID: campaign, RunID: run, Type: model.FindingServerError, Status: model.FindingUnconfirmed, Signature: "attempt fixture", CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(`INSERT INTO finding_occurrences(run_id,finding_id,campaign_id) VALUES($1,$2,$3)`, run, finding, campaign); err != nil {
		t.Fatal(err)
	}
	source := contract.AttemptSource{SnapshotID: uuid.NewString(), EvidenceID: uuid.NewString(), FindingID: finding, CampaignID: campaign, OccurrenceRunID: run, ArtifactID: uuid.NewString(), ArtifactRunID: uuid.NewString(), ArtifactSHA256: strings.Repeat("a", 64), ArtifactSizeBytes: 1234}
	bundle := attemptJSON(t, map[string]any{
		"schema_version": 1, "task_id": w.Document.Task.ID, "step_id": triageStep, "plan_version": 1, "constraints_ref": w.Document.Task.ApprovedConstraintsRef,
		"sources":  []map[string]any{{"source_ref": fuzzerDelegation, "campaign_ref": campaign, "run_ref": run}},
		"input":    map[string]any{"finding_refs": []string{finding}, "run_refs": []string{run}, "truncated": false},
		"evidence": []map[string]any{{"evidence_ref": source.EvidenceID, "finding_ref": finding, "run_refs": []string{run}, "artifact_ref": source.ArtifactID, "artifact_state": "READY", "artifact_sha256": source.ArtifactSHA256, "artifact_size_bytes": source.ArtifactSizeBytes, "artifact_run_ref": source.ArtifactRunID, "state": "ready"}},
	})
	sum := sha256.Sum256(bundle)
	source.SnapshotSHA256 = hex.EncodeToString(sum[:])
	if err := store.PutSnapshot(ctx, contract.Snapshot{ID: source.SnapshotID, TaskID: w.Document.Task.ID, Kind: "triage_evidence", SHA256: source.SnapshotSHA256, Content: bundle, ExpiresAt: time.Now().Add(time.Hour), Available: true}, w.Document.Task.Epoch); err != nil {
		t.Fatal(err)
	}
	attempt := contract.ReproductionAttempt{ID: uuid.NewString(), Owner: contract.AttemptOwner{TaskID: w.Document.Task.ID, PlanVersion: 1, StepID: triageStep, DelegationID: triageDelegation, ActionID: uuid.NewString(), RequestKey: uuid.NewString()}, Source: source, Runs: 1, Epoch: w.Document.Task.Epoch, State: contract.AttemptReserved, Result: contract.AttemptResult{Verdict: "unknown", Runs: 1}, CreatedAt: time.Now().Truncate(time.Second).UTC()}
	if !autopilotAttemptSnapshotSource(bundle, w.Document, attempt) {
		_, inputErr := roles.ParseInput("triage", input)
		_, dataErr := roles.DecodeData("fuzzer", fuzzerResult)
		t.Fatal("fixture snapshot source mismatch", inputErr, dataErr)
	}
	return attemptDBFixture{db: database, store: store, findings: findings, initial: w, attempt: attempt}
}

func attemptDBWrite(t *testing.T, doc contract.Document, a contract.ReproductionAttempt, create bool, before contract.AttemptState, claim string) contract.AttemptWrite {
	t.Helper()
	w := autopilotNextWrite(t, doc, "attempt_changed")
	w.Receipt.EntityID = a.ID
	w.Document.Receipts[w.Receipt.KeyHash] = w.Receipt
	status, resourceStatus := "accepted", "reserved"
	switch a.State {
	case contract.AttemptRunning:
		status, resourceStatus = "running", "active"
	case contract.AttemptUnknown:
		status, resourceStatus = "unknown", "unknown"
	case contract.AttemptCompleted:
		status, resourceStatus = "completed", "terminal"
	case contract.AttemptCancelled:
		status, resourceStatus = "cancelled", "terminal"
	case contract.AttemptFailed, contract.AttemptInterrupted:
		status, resourceStatus = "failed", "terminal"
	}
	w.Document.Actions[a.Owner.ActionID] = contract.Action{ID: a.Owner.ActionID, StepID: a.Owner.StepID, Kind: "reproduce", RequestKey: a.Owner.RequestKey, Status: status}
	resourceID := uuid.NewString()
	for id, r := range w.Document.Resources {
		if r.ResourceID == a.ID && r.Kind == "reproduction" {
			resourceID = id
		}
	}
	w.Document.Resources[resourceID] = contract.Resource{ID: resourceID, ActionID: a.Owner.ActionID, Kind: "reproduction", ResourceID: a.ID, RunID: a.Source.OccurrenceRunID, Status: resourceStatus}
	return contract.AttemptWrite{Write: w, Attempt: a, Create: create, ExpectedState: before, ExpectedClaimID: claim}
}

func reserveAttemptDB(t *testing.T, f attemptDBFixture) contract.AttemptWrite {
	t.Helper()
	w := attemptDBWrite(t, f.initial.Document, f.attempt, true, "", "")
	if _, err := f.store.SaveAttempt(context.Background(), w); err != nil {
		t.Fatal("reserve attempt", err)
	}
	return w
}

func TestLiveAutopilotAttemptAtomicIdentityAndHistory(t *testing.T) {
	f := newAttemptDBFixture(t, false)
	ctx := context.Background()
	w := reserveAttemptDB(t, f)
	if _, err := f.store.SaveAttempt(ctx, w); err != nil {
		t.Fatal("same admission lost receipt", err)
	}
	if _, err := f.store.GetAttempt(ctx, uuid.NewString(), f.attempt.ID); !errors.Is(err, contract.ErrNotFound) {
		t.Fatal("foreign task read attempt", err)
	}
	if claimed, err := f.findings.ClaimReproduction(ctx); err != nil || claimed != nil {
		t.Fatal("metadata entered manual replay queue", claimed, err)
	}
	if _, err := f.findings.EnqueueReproduce(ctx, f.attempt.Source.FindingID, 1); !errors.Is(err, model.ErrReproductionConflict) {
		t.Fatal("manual admission stole task slot", err)
	}
	claimed := f.attempt
	claimed.State, claimed.ClaimID, claimed.StartedAt = contract.AttemptRunning, uuid.NewString(), time.Now().Round(time.Microsecond).UTC()
	claim := attemptDBWrite(t, w.Write.Document, claimed, false, contract.AttemptReserved, "")
	if _, err := f.store.SaveAttempt(ctx, claim); err != nil {
		t.Fatal(err)
	}
	terminal := claimed
	terminal.State, terminal.FinishedAt = contract.AttemptCompleted, time.Now().Round(time.Microsecond).UTC()
	terminal.Result = contract.AttemptResult{Verdict: "inconclusive", CompletionReason: "completed", Runs: 1, CompletedRuns: 1}
	finish := attemptDBWrite(t, claim.Write.Document, terminal, false, contract.AttemptRunning, claimed.ClaimID)
	if _, err := f.store.SaveAttempt(ctx, finish); err != nil {
		t.Fatal(err)
	}
	if _, err := f.findings.EnqueueReproduce(ctx, f.attempt.Source.FindingID, 1); err != nil {
		t.Fatal("terminal task record retained manual slot", err)
	}
	legacy, err := f.findings.ClaimReproduction(ctx)
	if err != nil || legacy == nil {
		t.Fatal(legacy, err)
	}
	legacy.Status = model.ReproduceNotReproduced
	legacy.Result = model.ReproductionResult{Verdict: "not_reproduced", Runs: 1, CompletedRuns: 1}
	if err := f.findings.CompleteReproduction(ctx, *legacy); err != nil {
		t.Fatal(err)
	}
	historical, err := f.store.GetAttempt(ctx, f.attempt.Owner.TaskID, f.attempt.ID)
	if err != nil || !reflect.DeepEqual(*historical, terminal) || historical.Source.ArtifactRunID == historical.Source.OccurrenceRunID {
		t.Fatal("manual result changed immutable task history/provenance", historical, err)
	}
	for _, mutation := range []string{
		`document=jsonb_set(document,'{owner,action_id}',to_jsonb(gen_random_uuid()::text))`,
		`document=jsonb_set(document,'{source,occurrence_run_id}',to_jsonb(gen_random_uuid()::text))`,
		`document=jsonb_set(document,'{state}','"running"')`,
		`document=jsonb_set(document,'{result,verdict}','"not_reproduced"')`,
		`document=jsonb_set(document,'{claim_id}',to_jsonb(gen_random_uuid()::text))`,
	} {
		if _, err := f.db.DB.Exec(`UPDATE autopilot_reproduction_attempts SET `+mutation+` WHERE id=$1`, terminal.ID); err == nil {
			t.Fatal("direct SQL rewrote immutable history", mutation)
		}
	}
	if _, err := f.store.SaveAttempt(ctx, finish); err != nil {
		t.Fatal("terminal retry lost first receipt", err)
	}
	page, err := f.store.ListAttempts(ctx, terminal.Owner.TaskID, 16, 0)
	if err != nil || len(page) != 1 || !reflect.DeepEqual(page[0], terminal) {
		t.Fatal(page, err)
	}
	next := f.attempt
	next.ID, next.Owner.ActionID, next.Owner.RequestKey, next.CreatedAt = uuid.NewString(), uuid.NewString(), uuid.NewString(), terminal.CreatedAt.Add(100*time.Millisecond)
	second := attemptDBWrite(t, finish.Write.Document, next, true, "", "")
	if _, err := f.store.SaveAttempt(ctx, second); err != nil {
		t.Fatal("later task attempt could not take settled slot", err)
	}
	late := attemptDBWrite(t, second.Write.Document, terminal, false, contract.AttemptRunning, claimed.ClaimID)
	if _, err := f.store.SaveAttempt(ctx, late); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("old completion changed later attempt", err)
	}
	prior, _ := f.store.GetAttempt(ctx, terminal.Owner.TaskID, terminal.ID)
	current, _ := f.store.GetAttempt(ctx, next.Owner.TaskID, next.ID)
	if !reflect.DeepEqual(*prior, terminal) || !reflect.DeepEqual(*current, next) {
		t.Fatal("later attempt overwrote earlier history or accepted late completion", prior, current)
	}
	ordered, err := f.store.ListAttempts(ctx, terminal.Owner.TaskID, 16, 0)
	if err != nil || len(ordered) != 2 || ordered[0].ID != next.ID || ordered[1].ID != terminal.ID {
		t.Fatal("fractional timestamps reordered immutable history", ordered, err)
	}
	assertBatchQuota(t, f.db)
}

func TestLiveAutopilotAttemptManualAdmissionRace(t *testing.T) {
	for _, partitioned := range []bool{false, true} {
		t.Run(map[bool]string{false: "ordinary", true: "partitioned"}[partitioned], func(t *testing.T) {
			f := newAttemptDBFixture(t, partitioned)
			ctx := context.Background()
			w := attemptDBWrite(t, f.initial.Document, f.attempt, true, "", "")
			var taskErr, manualErr error
			var wg sync.WaitGroup
			start := make(chan struct{})
			wg.Go(func() { <-start; _, taskErr = f.store.SaveAttempt(ctx, w) })
			wg.Go(func() { <-start; _, manualErr = f.findings.EnqueueReproduce(ctx, f.attempt.Source.FindingID, 1) })
			close(start)
			wg.Wait()
			if (taskErr == nil) == (manualErr == nil) {
				t.Fatal("both admission paths won/lost", taskErr, manualErr)
			}
			if taskErr != nil && !errors.Is(taskErr, contract.ErrConflict) || manualErr != nil && !errors.Is(manualErr, model.ErrReproductionConflict) {
				t.Fatal("unexpected conflict", taskErr, manualErr)
			}
			if taskErr == nil {
				if _, err := f.findings.EnqueueReproduce(ctx, f.attempt.Source.FindingID, 1); !errors.Is(err, model.ErrReproductionConflict) {
					t.Fatal("manual retry stole task attempt", err)
				}
			} else {
				if _, err := f.store.SaveAttempt(ctx, w); !errors.Is(err, contract.ErrConflict) {
					t.Fatal("task retry stole manual attempt", err)
				}
			}
			assertBatchQuota(t, f.db)
		})
	}
}

func TestLiveAutopilotAttemptSettlementAtFullQuotaAndAfterSourceDeletion(t *testing.T) {
	f := newAttemptDBFixture(t, false)
	ctx := context.Background()
	w := reserveAttemptDB(t, f)
	if _, err := f.db.DB.Exec(`DELETE FROM findings WHERE id=$1`, f.attempt.Source.FindingID); err != nil {
		t.Fatal(err)
	}
	var bytesBefore, rowsBefore int64
	if err := f.db.DB.QueryRow(`UPDATE storage_budget SET max_bytes=used_bytes,max_rows=used_rows WHERE id RETURNING used_bytes,used_rows`).Scan(&bytesBefore, &rowsBefore); err != nil {
		t.Fatal(err)
	}
	if err := f.store.RequestStop(ctx, f.attempt.Owner.TaskID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.SaveAttempt(ctx, w); err != nil {
		t.Fatal("accepted identity disappeared after Stop/source deletion", err)
	}
	changed := w
	changed.Write.Receipt.Fingerprint = "different"
	if _, err := f.store.SaveAttempt(ctx, changed); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("changed retry fingerprint accepted", err)
	}
	cancelled := f.attempt
	cancelled.State, cancelled.CancelRequested, cancelled.FinishedAt = contract.AttemptCancelled, true, time.Now().Round(time.Microsecond).UTC()
	cancelled.Result = contract.AttemptResult{Verdict: "unknown", CompletionReason: "cancelled", Runs: 1}
	finish := attemptDBWrite(t, w.Write.Document, cancelled, false, contract.AttemptReserved, "")
	finish.Write.Document.Task.State, finish.Write.AllowStopped, finish.Write.Control = contract.Cancelled, true, true
	if _, err := f.store.SaveAttempt(ctx, finish); err != nil {
		t.Fatal("reserved completion needed capacity or source", err)
	}
	var bytesAfter, rowsAfter int64
	if err := f.db.DB.QueryRow(`SELECT used_bytes,used_rows FROM storage_budget WHERE id`).Scan(&bytesAfter, &rowsAfter); err != nil || bytesAfter != bytesBefore || rowsAfter != rowsBefore {
		t.Fatal("prepaid attempt capacity drift", bytesBefore, bytesAfter, rowsBefore, rowsAfter, err)
	}
	assertBatchQuota(t, f.db)
}

func TestLiveAutopilotAttemptIndependentFenceAndRecovery(t *testing.T) {
	f := newAttemptDBFixture(t, false)
	ctx := context.Background()
	w := reserveAttemptDB(t, f)
	// Generic link bookkeeping must never make an outstanding ledger disappear.
	mislinked := autopilotNextWrite(t, w.Write.Document, "legacy_links_terminal")
	for id, action := range mislinked.Document.Actions {
		action.Status = "completed"
		mislinked.Document.Actions[id] = action
	}
	for id, resource := range mislinked.Document.Resources {
		resource.Status = "terminal"
		mislinked.Document.Resources[id] = resource
	}
	mislinked.Document.Task.State = contract.Completed
	if _, err := f.store.Save(ctx, mislinked); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("generic Save bypassed attempt fence", err)
	}
	// A legacy terminal task is still protected by the independent compaction
	// and recovery predicates even if all generic links were prematurely settled.
	raw := attemptJSON(t, mislinked.Document)
	if _, err := f.db.DB.Exec(`UPDATE autopilot_tasks SET document=$2 WHERE id=$1`, f.attempt.Owner.TaskID, raw); err != nil {
		t.Fatal(err)
	}
	if n, err := f.store.Compact(ctx, time.Now().Add(2*time.Hour), 128); err != nil || n != 0 {
		t.Fatal("outstanding attempt allowed snapshot compaction", n, err)
	}
	if err := f.store.Recover(ctx, "new-attempt-epoch"); err != nil {
		t.Fatal(err)
	}
	record, err := f.store.GetAttempt(ctx, f.attempt.Owner.TaskID, f.attempt.ID)
	if err != nil || record.State != contract.AttemptInterrupted || record.Result.Verdict != "unknown" || record.Result.CompletionReason != "process_interrupted" || record.Epoch != f.attempt.Epoch {
		t.Fatal("recovery fabricated a verdict or changed ownership", record, err)
	}
	v, err := f.store.Get(ctx, f.attempt.Owner.TaskID)
	if err != nil || v.Document.Task.State != contract.Interrupted || v.Document.Actions[f.attempt.Owner.ActionID].Status != "failed" {
		t.Fatal("recovery did not atomically settle task links", v, err)
	}
	for _, r := range v.Document.Resources {
		if r.Kind == "reproduction" && r.ResourceID == record.ID && r.Status != "terminal" {
			t.Fatal("recovery retained active resource", r)
		}
	}
	revision := v.Document.Task.Revision
	if err := f.store.Recover(ctx, "new-attempt-epoch"); err != nil {
		t.Fatal(err)
	}
	v, _ = f.store.Get(ctx, f.attempt.Owner.TaskID)
	if v.Document.Task.Revision != revision {
		t.Fatal("recovery rewrote settled history")
	}
	assertBatchQuota(t, f.db)
}

func TestLiveAutopilotAttemptRejectsInvalidSourceAndTerminalResult(t *testing.T) {
	f := newAttemptDBFixture(t, false)
	for _, mode := range []string{"finding", "source_run", "artifact_run", "digest", "delegation", "verdict"} {
		t.Run(mode, func(t *testing.T) {
			a := f.attempt
			switch mode {
			case "finding":
				a.Source.FindingID = uuid.NewString()
			case "source_run":
				a.Source.OccurrenceRunID = uuid.NewString()
			case "artifact_run":
				a.Source.ArtifactRunID = a.Source.OccurrenceRunID
			case "digest":
				a.Source.SnapshotSHA256 = strings.Repeat("b", 64)
			case "delegation":
				a.Owner.DelegationID = uuid.NewString()
			case "verdict":
				a.Result.Verdict = "not_reproduced"
			}
			if _, err := f.store.SaveAttempt(context.Background(), attemptDBWrite(t, f.initial.Document, a, true, "", "")); err == nil {
				t.Fatal("invalid source/result admitted")
			}
			v, err := f.store.Get(context.Background(), f.attempt.Owner.TaskID)
			if err != nil || v.Document.Task.Revision != f.initial.Document.Task.Revision || len(v.Document.Actions) != 0 {
				t.Fatal("rejected attempt left partial task bookkeeping", v, err)
			}
		})
	}
	w := reserveAttemptDB(t, f)
	invalid := f.attempt
	invalid.State, invalid.FinishedAt = contract.AttemptCompleted, time.Now().UTC()
	invalid.Result = contract.AttemptResult{Verdict: "not_reproduced", CompletionReason: "completed", Runs: 1}
	if _, err := f.store.SaveAttempt(context.Background(), attemptDBWrite(t, w.Write.Document, invalid, false, contract.AttemptReserved, "")); !errors.Is(err, contract.ErrInvalid) {
		t.Fatal("unfinished work became negative verdict", err)
	}
}

func TestLiveAutopilotAttemptMigrationRoundTrip(t *testing.T) {
	f := newAttemptDBFixture(t, false)
	_ = reserveAttemptDB(t, f)
	for range 2 {
		for _, direction := range []string{"down", "up"} {
			source, err := migrationsFS.ReadFile("migrations/046_autopilot_reproduction_attempts." + direction + ".sql")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.db.DB.Exec(string(source)); err != nil {
				t.Fatal(direction, err)
			}
			assertBatchQuota(t, f.db)
		}
	}
}

func TestLiveAutopilotAttemptAdmissionAtFullQuotaRollsBack(t *testing.T) {
	f := newAttemptDBFixture(t, false)
	ctx := context.Background()
	if _, err := f.db.DB.Exec(`UPDATE storage_budget SET max_bytes=used_bytes,max_rows=used_rows WHERE id`); err != nil {
		t.Fatal(err)
	}
	w := attemptDBWrite(t, f.initial.Document, f.attempt, true, "", "")
	if _, err := f.store.SaveAttempt(ctx, w); !errors.Is(err, contract.ErrLimit) {
		t.Fatal("attempt admitted without prepaid completion capacity", err)
	}
	v, err := f.store.Get(ctx, f.attempt.Owner.TaskID)
	if err != nil || v.Document.Task.Revision != f.initial.Document.Task.Revision || len(v.Document.Actions) != 0 || len(v.Document.Resources) != 0 {
		t.Fatal("failed capacity admission partially committed links", v, err)
	}
	if _, err := f.store.GetAttempt(ctx, f.attempt.Owner.TaskID, f.attempt.ID); !errors.Is(err, contract.ErrNotFound) {
		t.Fatal("failed capacity admission left attempt record", err)
	}
	assertBatchQuota(t, f.db)
}

func TestLiveAutopilotAttemptClaimFences(t *testing.T) {
	for _, mode := range []string{"closed_role", "new_plan", "wrong_claim", "reserved_claim_rotation", "cancelled_then_late_completion"} {
		t.Run(mode, func(t *testing.T) {
			f := newAttemptDBFixture(t, false)
			ctx := context.Background()
			w := reserveAttemptDB(t, f)
			current := w.Write.Document
			a := f.attempt
			a.State, a.ClaimID, a.StartedAt = contract.AttemptRunning, uuid.NewString(), time.Now().Round(time.Microsecond).UTC()
			switch mode {
			case "closed_role", "new_plan":
				update := autopilotNextWrite(t, current, "changed_owner")
				if mode == "closed_role" {
					delegation := update.Document.Delegations[a.Owner.DelegationID]
					delegation.Status = "completed"
					update.Document.Delegations[delegation.ID] = delegation
				} else {
					update.Document.Task.PlanVersion++
				}
				if _, err := f.store.Save(ctx, update); err != nil {
					t.Fatal(err)
				}
				current = update.Document
			case "wrong_claim":
				if _, err := f.store.SaveAttempt(ctx, attemptDBWrite(t, current, a, false, contract.AttemptReserved, uuid.NewString())); !errors.Is(err, contract.ErrConflict) {
					t.Fatal("wrong generation claimed record", err)
				}
				return
			case "reserved_claim_rotation":
				a.State, a.StartedAt = contract.AttemptReserved, time.Time{}
				if _, err := f.store.SaveAttempt(ctx, attemptDBWrite(t, current, a, false, contract.AttemptReserved, "")); !errors.Is(err, contract.ErrConflict) {
					t.Fatal("claim rotated without claiming", err)
				}
				return
			case "cancelled_then_late_completion":
				cancelled := f.attempt
				cancelled.State, cancelled.CancelRequested, cancelled.FinishedAt = contract.AttemptCancelled, true, time.Now().Round(time.Microsecond).UTC()
				cancelled.Result = contract.AttemptResult{Verdict: "unknown", CompletionReason: "cancelled", Runs: 1}
				cancel := attemptDBWrite(t, current, cancelled, false, contract.AttemptReserved, "")
				if _, err := f.store.SaveAttempt(ctx, cancel); err != nil {
					t.Fatal(err)
				}
				current = cancel.Write.Document
			}
			if _, err := f.store.SaveAttempt(ctx, attemptDBWrite(t, current, a, false, contract.AttemptReserved, "")); err == nil {
				t.Fatal("claim crossed the owning role/plan/terminal fence")
			}
			saved, err := f.store.GetAttempt(ctx, f.attempt.Owner.TaskID, f.attempt.ID)
			if err != nil || saved.ClaimID != "" {
				t.Fatal("rejected claim changed history", saved, err)
			}
		})
	}
}

func TestLiveAutopilotAttemptStoredAuthorityProjectionKeepsOriginFences(t *testing.T) {
	f := newAttemptDBFixture(t, false)
	snapshot, err := f.store.GetSnapshot(context.Background(), f.attempt.Owner.TaskID, f.attempt.Source.SnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"input_digest", "input_selected_result", "input_plan", "result_run", "result_invalid_uuid", "result_completion", "host_run"} {
		t.Run(mode, func(t *testing.T) {
			var doc contract.Document
			if err := json.Unmarshal(attemptJSON(t, f.initial.Document), &doc); err != nil {
				t.Fatal(err)
			}
			owner := doc.Delegations[f.attempt.Owner.DelegationID]
			if strings.HasPrefix(mode, "input_") {
				if mode == "input_digest" {
					owner.Execution.Input = append(owner.Execution.Input, ' ')
				} else {
					input, valid := attemptStoredTriageAuthority(owner.Execution.Input)
					if !valid {
						t.Fatal("accepted input projection is invalid")
					}
					if mode == "input_plan" {
						input.PlanVersion++
					} else {
						input.Input.Sources[0].ID = uuid.NewString()
					}
					owner.Execution.Input = attemptJSON(t, input)
					sum := sha256.Sum256(owner.Execution.Input)
					owner.Execution.InputSHA256 = hex.EncodeToString(sum[:])
				}
				doc.Delegations[owner.ID] = owner
			} else {
				for id, delegation := range doc.Delegations {
					if delegation.Execution.RoleID != "fuzzer" {
						continue
					}
					if mode == "host_run" {
						state := doc.FuzzerSteps[delegation.StepID]
						state.RunID = uuid.NewString()
						doc.FuzzerSteps[delegation.StepID] = state
					} else {
						result, valid := attemptStoredFuzzerAuthority(delegation.Result.Data)
						if !valid {
							t.Fatal("accepted result projection is invalid")
						}
						switch mode {
						case "result_run":
							result.RunRefs = []string{uuid.NewString()}
						case "result_invalid_uuid":
							result.RunRefs = []string{"invalid"}
						case "result_completion":
							result.CompletionCondition = "run_started"
						}
						delegation.Result.Data = attemptJSON(t, result)
						doc.Delegations[id] = delegation
					}
				}
			}
			if autopilotAttemptSnapshotSource(snapshot.Content, doc, f.attempt) {
				t.Fatal("stored identity projection accepted a changed origin")
			}
		})
	}
}
