package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"sync"
	"testing"
	"time"

	"ffuuzz/internal/autopilot"
	"ffuuzz/internal/autopilot/contract"
	"github.com/google/uuid"
)

func attemptSettlementAssertTerminal(t *testing.T, f *attemptE2EFixture, state contract.AttemptState, verdict, code string) *contract.ReproductionAttempt {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	record, err := f.store.GetAttempt(ctx, f.task, f.attempt.ID)
	if err != nil || record == nil || record.State != state || record.Result.Verdict != verdict || record.Result.ErrorCode != code || record.Owner != f.attempt.Owner || record.Source != f.source || record.ClaimID != f.attempt.ClaimID || record.Epoch != f.attempt.Epoch || record.Runs != f.attempt.Runs || !record.CreatedAt.Equal(f.attempt.CreatedAt) || !record.StartedAt.Equal(f.attempt.StartedAt) || record.FinishedAt.IsZero() || !contract.ValidAttemptResult(record.State, record.Runs, record.Result) {
		t.Fatal("terminal result lost its factual state or immutable owner/source", record, err)
	}
	view, err := f.store.Get(ctx, f.task)
	if err != nil {
		t.Fatal(err)
	}
	action := view.Document.Actions[record.Owner.ActionID]
	wantAction := "failed"
	switch state {
	case contract.AttemptCompleted:
		wantAction = "completed"
	case contract.AttemptCancelled:
		wantAction = "cancelled"
	}
	if action.Status != wantAction {
		t.Fatal("attempt and task action were not settled atomically", action)
	}
	resources := 0
	for _, resource := range view.Document.Resources {
		if resource.Kind == "reproduction" && resource.ResourceID == record.ID {
			resources++
			if resource.ActionID != record.Owner.ActionID || resource.RunID != record.Source.OccurrenceRunID || resource.Status != "terminal" {
				t.Fatal("attempt and task resource were not settled atomically", resource)
			}
		}
	}
	if resources != 1 {
		t.Fatal("attempt lost its exact resource", resources)
	}
	var manual int
	if err := f.base.database.DB.GetContext(ctx, &manual, `SELECT count(*) FROM findings WHERE id=$1 AND (COALESCE(reproduce_status,'')<>'' OR reproduce_attempt_id IS NOT NULL OR reproduce_result IS NOT NULL)`, f.source.FindingID); err != nil || manual != 0 {
		t.Fatal("task result modified the manual reproduction projection", manual, err)
	}
	encoded, err := json.Marshal(record)
	if err != nil || bytes.Contains(encoded, []byte("PRIVATE")) || bytes.Contains(encoded, []byte("fixture.invalid")) || bytes.Contains(encoded, []byte("/fixture")) {
		t.Fatal("private input or raw error escaped into the terminal record", err)
	}
	return record
}

func TestPreparedAttemptSettlementPersistsExactResultAndReusesTerminalClaim(t *testing.T) {
	f := newAttemptE2EFixture(t)
	snapshot, err := f.service.GetSnapshot(context.Background(), f.task, f.source.SnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	findingReads, receiptReads := f.findings.reads, f.receipts.reads
	record, err := f.executePrepared(context.Background(), f.attempt.ClaimID)
	if err != nil || record == nil || record.Result.CompletedRuns != 3 || record.Result.MatchedRuns != 3 || record.Result.HealthyControls != 6 || len(record.Result.Samples) != 9 {
		t.Fatal("existing evaluator measurements were not saved", record, err)
	}
	saved := attemptSettlementAssertTerminal(t, f, contract.AttemptCompleted, "reproduced", "")
	if !reflect.DeepEqual(record, saved) || saved.Source.ArtifactRunID == saved.Source.OccurrenceRunID {
		t.Fatal("returned record or historical artifact provenance changed", record, saved)
	}
	if f.findings.reads != findingReads || f.receipts.reads != receiptReads {
		t.Fatal("settlement fetched mutable source storage again")
	}
	after, err := f.service.GetSnapshot(context.Background(), f.task, f.source.SnapshotID)
	if err != nil || !reflect.DeepEqual(snapshot, after) {
		t.Fatal("settlement changed immutable evidence", err)
	}
	repeat, err := f.executePrepared(context.Background(), f.attempt.ClaimID)
	if err != nil || !reflect.DeepEqual(saved, repeat) {
		t.Fatal("same terminal claim did not return its saved history", repeat, err)
	}
	if wrong, err := f.executePrepared(context.Background(), uuid.NewString()); wrong != nil || !errors.Is(err, contract.ErrPermission) && !errors.Is(err, contract.ErrOwnership) {
		t.Fatal("foreign claim accessed saved terminal history", wrong, err)
	}
	attemptE2EAssertAccounting(t, f, 9)
}

func TestPreparedAttemptSettlementLostAcknowledgementDoesNotRepeatHTTP(t *testing.T) {
	f := newAttemptE2EFixtureWithOptions(t, attemptE2EOptions{reserveOnly: true})
	host := attemptLifecycleHost(t, f, f.service)
	f.base.store.loseNextTerminal.Store(true)
	if _, err := host.Start(context.Background(), autopilot.StartAttemptRequest{TaskID: f.task, AttemptID: f.attempt.ID}); err != nil {
		t.Fatal(err)
	}
	record := attemptLifecycleWait(t, f.service, f.task, f.attempt.ID)
	attemptLifecycleAssertCompleted(t, f, record)
	if f.base.store.loseNextTerminal.Load() || f.base.store.terminalSaves.Load() < 1 || f.base.store.terminalSaves.Load() > 5 {
		t.Fatal("terminal fault was not observed and reconciled", record, f.base.store.terminalSaves.Load())
	}

	view, err := f.store.Get(context.Background(), f.task)
	if err != nil {
		t.Fatal(err)
	}
	completions := 0
	for _, event := range view.Document.Events {
		if event.Kind == "reproduction_completed" && event.EntityID == f.attempt.ID {
			completions++
		}
	}
	if completions != 1 {
		t.Fatal("lost acknowledgement committed terminal history more than once", completions)
	}
	attemptE2EAssertAccounting(t, f, 9)
}

func TestPreparedAttemptSettlementStorageFailureFencesWithoutInventingResult(t *testing.T) {
	f := newAttemptE2EFixture(t)
	f.base.store.failTerminal.Store(true)
	record, err := f.executePrepared(context.Background(), f.attempt.ClaimID)
	if record != nil || !errors.Is(err, contract.ErrInterrupted) {
		t.Fatal("unknown persistence outcome claimed a factual terminal result", record, err)
	}
	if f.base.store.terminalSaves.Load() < 1 || f.base.store.terminalSaves.Load() > 5 {
		t.Fatal("terminal storage retries were not bounded", f.base.store.terminalSaves.Load())
	}
	attemptE2EAssertUnsettledIdentity(t, f)
	attemptE2EAssertAccounting(t, f, 9)
	if _, err := f.service.TaskContext(context.Background(), f.task); !errors.Is(err, contract.ErrInterrupted) {
		t.Fatal("unconfirmed result did not fence subsequent task work", err)
	}
	if _, err := f.executePrepared(context.Background(), f.attempt.ClaimID); err == nil {
		t.Fatal("unconfirmed result granted another execution")
	}
	attemptE2EAssertAccounting(t, f, 9)
}

func TestPreparedAttemptSettlementBudgetDenialIsUnknownFailure(t *testing.T) {
	f := newAttemptE2EFixture(t)
	view, err := f.service.Get(context.Background(), f.task)
	if err != nil {
		t.Fatal(err)
	}
	attemptE2EApprove(t, f, "settlement-target-limit", view.Document.Task.ApprovedConstraintsRef, 2)
	record, err := f.executePrepared(context.Background(), f.attempt.ClaimID)
	if err != nil || record == nil {
		t.Fatal("known budget denial did not save its execution facts", record, err)
	}
	attemptSettlementAssertTerminal(t, f, contract.AttemptFailed, "unknown", "BUDGET_EXHAUSTED")
	attemptE2EAssertAccounting(t, f, 2)
	budget, err := f.store.GetBudget(context.Background(), f.task)
	if err != nil || !budget.Exhausted {
		t.Fatal("saved failure cleared shared budget exhaustion", budget, err)
	}
	repeat, err := f.executePrepared(context.Background(), f.attempt.ClaimID)
	if err != nil || !reflect.DeepEqual(record, repeat) {
		t.Fatal("known failure retry did not return saved history", repeat, err)
	}
	attemptE2EAssertAccounting(t, f, 2)
}

func TestPreparedAttemptSettlementRetainsInconclusiveDetectorReason(t *testing.T) {
	f := newAttemptE2EFixture(t)
	f.transport = func(request *http.Request) (*http.Response, error) {
		return attemptE2EResponse(request, http.StatusInternalServerError), nil
	}
	record, err := f.executePrepared(context.Background(), f.attempt.ClaimID)
	if err != nil || record == nil || record.Result.DetectorReason != "baseline_server_error" {
		t.Fatal("unhealthy baseline lost its factual inconclusive reason", record, err)
	}
	saved := attemptSettlementAssertTerminal(t, f, contract.AttemptCompleted, "inconclusive", "")
	if !reflect.DeepEqual(saved, record) || f.sends.Load() == 0 {
		t.Fatal("saved detector reason differs from the actual evaluation", record, saved)
	}
	attemptE2EAssertAccounting(t, f, f.sends.Load())
}

func TestPreparedAttemptSettlementStopAndShutdownWaitForResult(t *testing.T) {
	for _, mode := range []string{"attempt_cancel", "task_stop", "task_shutdown"} {
		t.Run(mode, func(t *testing.T) {
			f := newAttemptE2EFixture(t)
			body := &attemptE2EBlockingBody{started: make(chan struct{}), cancelled: make(chan struct{}), allowExit: make(chan struct{}), closed: make(chan struct{})}
			release := sync.OnceFunc(func() { close(body.allowExit) })
			defer release()
			f.transport = func(request *http.Request) (*http.Response, error) {
				body.ctx = request.Context()
				response := attemptE2EResponse(request, http.StatusOK)
				response.Body = body
				return response, nil
			}
			type outcome struct {
				record *contract.ReproductionAttempt
				err    error
			}
			done := make(chan outcome, 1)
			go func() {
				record, err := f.executePrepared(context.Background(), f.attempt.ClaimID)
				done <- outcome{record, err}
			}()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			select {
			case <-body.started:
			case <-ctx.Done():
				t.Fatal("execution did not enter response work")
			}
			switch mode {
			case "attempt_cancel":
				if _, err := f.service.CancelReproductionAttempt(ctx, autopilot.AttemptRequest{Command: f.base.command(t, "settlement-cancel"), AttemptID: f.attempt.ID}); err != nil {
					t.Fatal(err)
				}
			case "task_stop":
				stopped, err := f.service.Stop(ctx, f.base.command(t, "settlement-stop"))
				if err != nil || !stopped.Accepted {
					t.Fatal("Stop was not accepted", stopped, err)
				}
			}
			if mode != "task_shutdown" {
				select {
				case <-body.cancelled:
				case <-ctx.Done():
					t.Fatal("accepted command did not cancel the actual response read")
				}
			}
			shutdown := make(chan error, 1)
			go func() { shutdown <- f.service.Close(ctx) }()
			select {
			case <-body.cancelled:
			case <-ctx.Done():
				t.Fatal("shutdown did not cancel the actual response read")
			}
			select {
			case err := <-shutdown:
				t.Fatal("shutdown finished while response work was still running", err)
			default:
			}
			attemptE2EAssertUnsettledIdentity(t, f)
			release()
			select {
			case got := <-done:
				if got.err != nil || got.record == nil || got.record.State != contract.AttemptCancelled || got.record.Result.Verdict != "unknown" {
					t.Fatal("interruption was not saved after body work drained", got.record, got.err)
				}
			case <-ctx.Done():
				t.Fatal("cancelled execution did not settle")
			}
			select {
			case err := <-shutdown:
				if err != nil {
					t.Fatal(err)
				}
			case <-ctx.Done():
				t.Fatal("shutdown did not drain terminal result persistence")
			}
			attemptSettlementAssertTerminal(t, f, contract.AttemptCancelled, "unknown", "CANCELLED")
			select {
			case <-body.closed:
			default:
				t.Fatal("cancelled response was not closed")
			}
			attemptE2EAssertAccounting(t, f, 1)
		})
	}
}

func TestPreparedAttemptSettlementObserverCancellationDoesNotCancelAcceptedWork(t *testing.T) {
	f := newAttemptE2EFixture(t)
	started, resume := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	defer release()
	f.transport = func(request *http.Request) (*http.Response, error) {
		status := http.StatusOK
		if request.URL.RawQuery == "trigger" {
			status = http.StatusInternalServerError
		}
		response := attemptE2EResponse(request, status)
		if f.sends.Load() == 1 {
			response.Body = io.NopCloser(&attemptE2EGatedReader{ctx: request.Context(), reader: bytes.NewReader([]byte("original control")), started: started, resume: resume})
		}
		return response, nil
	}
	observer, cancel := context.WithCancel(context.Background())
	defer cancel()
	type outcome struct {
		record *contract.ReproductionAttempt
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		record, err := f.executePrepared(observer, f.attempt.ClaimID)
		done <- outcome{record, err}
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("execution did not enter the first owned response")
	}
	cancel()
	select {
	case got := <-done:
		t.Fatal("observer cancellation ended accepted settlement", got.record, got.err)
	default:
	}
	release()
	select {
	case got := <-done:
		if got.err != nil || got.record == nil || got.record.State != contract.AttemptCompleted {
			t.Fatal("accepted work inherited observer cancellation", got.record, got.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("accepted execution did not settle after response release")
	}
	attemptSettlementAssertTerminal(t, f, contract.AttemptCompleted, "reproduced", "")
	attemptE2EAssertAccounting(t, f, 9)
}

func TestPreparedAttemptSettlementRecoveryPreservesCompletedHistory(t *testing.T) {
	f := newAttemptE2EFixture(t)
	record, err := f.executePrepared(context.Background(), f.attempt.ClaimID)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.service.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	recovered, err := autopilot.New(f.base.store, func(context.Context) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := recovered.Close(context.Background()); err != nil {
			t.Error(err)
		}
	}()
	if err := recovered.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	saved := attemptSettlementAssertTerminal(t, f, contract.AttemptCompleted, "reproduced", "")
	if !reflect.DeepEqual(saved, record) {
		t.Fatal("recovery rewrote completed history", record, saved)
	}
	attemptE2EAssertAccounting(t, f, 9)
}
