package autopilot

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"github.com/google/uuid"
)

func assertReconciledIdentity(t *testing.T, before, after *contract.ReproductionAttempt) {
	t.Helper()
	if after == nil || after.Owner != before.Owner || after.Source != before.Source || after.ClaimID != before.ClaimID || after.Epoch != before.Epoch || after.Runs != before.Runs || !after.CreatedAt.Equal(before.CreatedAt) || !after.StartedAt.Equal(before.StartedAt) || after.FinishedAt.IsZero() {
		t.Fatal("reconciliation changed immutable history", before, after)
	}
}

func TestReconcileAttemptSettlesPreBindCancellationWithoutEffects(t *testing.T) {
	f, _, budget, record := claimedAttemptTraffic(t)
	if _, err := f.service.CancelReproductionAttempt(context.Background(), AttemptRequest{Command: f.cmd("cancel-before-binding"), AttemptID: record.ID}); err != nil {
		t.Fatal(err)
	}
	got, err := f.service.ReconcileReproductionAttempt(context.Background(), executedAttemptRequest(f.id, record))
	if err != nil || got.State != contract.AttemptCancelled || got.Result.Verdict != "unknown" || got.Result.ErrorCode != "CANCELLED" || !got.CancelRequested {
		t.Fatal("cancelled claim remained unresolved or gained a detector verdict", got, err)
	}
	assertReconciledIdentity(t, record, got)
	if len(budget.requests) != 0 || len(budget.settlements) != 0 {
		t.Fatal("metadata reconciliation changed traffic accounting")
	}
	repeat, err := f.service.ReconcileReproductionAttempt(context.Background(), executedAttemptRequest(f.id, record))
	if err != nil || !reflect.DeepEqual(got, repeat) {
		t.Fatal("terminal reconciliation changed history", repeat, err)
	}
}

func TestReconcileAttemptReservedCancellationKeepsEmptyClaim(t *testing.T) {
	f, _, budget, req := attemptTrafficFoundation(t)
	record, err := f.service.ReserveReproductionAttempt(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	got, err := f.service.ReconcileReproductionAttempt(context.Background(), ExecuteAttemptRequest{TaskID: f.id, AttemptID: record.ID})
	if err != nil || got.State != contract.AttemptCancelled || got.ClaimID != "" || !got.StartedAt.IsZero() || got.Result.Verdict != "unknown" {
		t.Fatal("unclaimed metadata was executed or left unresolved", got, err)
	}
	assertReconciledIdentity(t, record, got)
	if len(budget.requests) != 0 || len(budget.settlements) != 0 {
		t.Fatal("reserved reconciliation allocated a target permit")
	}
}

func TestReconcileAttemptSpentBindingRetainsUnknownOutcomeAndUsage(t *testing.T) {
	f, _, budget, record := claimedAttemptTraffic(t)
	ctx, guard, release := bindAttemptTraffic(t, f, record)
	settle, err := guard.Admit(ctx, attemptTrafficRequest(t, "GET", "/api/a"))
	if err != nil {
		t.Fatal(err)
	}
	settle()
	release()
	requests, settlements := len(budget.requests), len(budget.settlements)
	got, err := f.service.ReconcileReproductionAttempt(context.Background(), executedAttemptRequest(f.id, record))
	if err != nil || got.State != contract.AttemptInterrupted || got.Result.Verdict != "unknown" || got.Result.ErrorCode != "PROCESS_INTERRUPTED" || got.Result.CompletedRuns != 0 || len(got.Result.Samples) != 0 {
		t.Fatal("missing execution result invented measurements", got, err)
	}
	assertReconciledIdentity(t, record, got)
	if requests != 1 || settlements != 1 || len(budget.requests) != requests || len(budget.settlements) != settlements || !budget.settlements[0].Attempted {
		t.Fatal("reconciliation refunded or repeated an actual target attempt", budget.requests, budget.settlements)
	}
	if _, _, err := f.service.BindReproductionTraffic(context.Background(), f.id, record.ID, record.ClaimID, nil); err == nil {
		t.Fatal("settled spent claim obtained another execution")
	}
}

func TestReconcileAttemptRejectsActiveBindingAndLifecycle(t *testing.T) {
	for _, mode := range []string{"binding", "lifecycle"} {
		t.Run(mode, func(t *testing.T) {
			f, ledger, _, record := claimedAttemptTraffic(t)
			if mode == "binding" {
				_, _, release := bindAttemptTraffic(t, f, record)
				defer release()
			} else {
				f.service.mu.Lock()
				f.service.attemptRuns = map[string]*attemptLifecycle{f.id + "/" + record.ID: {active: true}}
				f.service.mu.Unlock()
			}
			got, err := f.service.ReconcileReproductionAttempt(context.Background(), executedAttemptRequest(f.id, record))
			if got != nil || !errors.Is(err, contract.ErrConflict) {
				t.Fatal("active work was terminalized by reconciliation", got, err)
			}
			retained, err := ledger.GetAttempt(context.Background(), f.id, record.ID)
			if err != nil || !reflect.DeepEqual(record, retained) {
				t.Fatal("rejected reconciliation changed the journal", retained, err)
			}
		})
	}
}

func TestReconcileAttemptSettlingLifecycleRequiresItsCountedPrivateContext(t *testing.T) {
	f, _, budget, record := claimedAttemptTraffic(t)
	_, finish, err := f.service.begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer finish()
	lease := &controlLease{service: f.service}
	lease.active.Store(true)
	defer lease.active.Store(false)
	run := &attemptLifecycle{active: true, settling: true, cancel: func() {}}
	f.service.mu.Lock()
	f.service.attemptRuns = map[string]*attemptLifecycle{f.id + "/" + record.ID: run}
	f.service.mu.Unlock()
	req := executedAttemptRequest(f.id, record)
	result := contract.AttemptResult{Verdict: "unknown", CompletionReason: "failed", ErrorCode: "INPUTS_UNAVAILABLE", Runs: record.Runs}
	if !f.service.retainAttemptSettlement(req, contract.AttemptFailed, result) {
		t.Fatal("known preparation failure was not retained")
	}
	for _, observer := range []context.Context{
		context.Background(),
		context.WithValue(context.Background(), attemptLifecycleKey{}, run),
		context.WithValue(context.Background(), controlLeaseKey{}, lease),
	} {
		got, err := f.service.ReconcileReproductionAttempt(observer, req)
		if got != nil || !errors.Is(err, contract.ErrConflict) {
			t.Fatal("outside observer reconciled an active settling worker", got, err)
		}
	}
	cleanup := context.WithValue(context.Background(), controlLeaseKey{}, lease)
	cleanup = context.WithValue(cleanup, attemptLifecycleKey{}, run)
	got, err := f.service.ReconcileReproductionAttempt(cleanup, req)
	if err != nil || got.State != contract.AttemptFailed || !attemptSettlementFactsEqual(got.Result, result) {
		t.Fatal("counted worker did not preserve its own published failure", got, err)
	}
	assertReconciledIdentity(t, record, got)
	f.service.mu.Lock()
	active := run.active
	f.service.mu.Unlock()
	if !active || len(budget.requests) != 0 || len(budget.settlements) != 0 {
		t.Fatal("metadata cleanup ended lifecycle ownership or changed usage")
	}
}

func TestReconcileAttemptRetriesRetainedFactsAndKeepsTaskFence(t *testing.T) {
	f, ledger, budget, record := claimedAttemptTraffic(t)
	ledger.failBefore = true
	matched := true
	result := contract.AttemptResult{Verdict: "reproduced", CompletionReason: "completed", Runs: record.Runs, CompletedRuns: record.Runs, MatchedRuns: record.Runs, Samples: []contract.AttemptSample{{Run: 1, Role: "candidate", Outcome: "response", HTTPStatus: 500, Matched: &matched}}}
	req := executedAttemptRequest(f.id, record)
	if !f.service.retainAttemptSettlement(req, contract.AttemptCompleted, result) {
		t.Fatal("valid execution facts were not retained")
	}
	matched = false
	result.Samples[0].HTTPStatus = 200
	if _, err := f.service.ReconcileReproductionAttempt(context.Background(), req); !errors.Is(err, contract.ErrInterrupted) {
		t.Fatal("failed metadata persistence claimed completion", err)
	}
	if !f.service.trafficTaskUncertain(f.id) {
		t.Fatal("uncertain persistence did not fence the task")
	}
	ledger.failBefore = false
	got, err := f.service.ReconcileReproductionAttempt(context.Background(), req)
	if err != nil || got.State != contract.AttemptCompleted || got.Result.Verdict != "reproduced" || len(got.Result.Samples) != 1 || got.Result.Samples[0].HTTPStatus != 500 || !*got.Result.Samples[0].Matched {
		t.Fatal("retained independent execution facts were not saved", got, err)
	}
	assertReconciledIdentity(t, record, got)
	if !f.service.trafficTaskUncertain(f.id) {
		t.Fatal("settling one attempt cleared the task-wide uncertainty fence")
	}
	f.service.mu.Lock()
	_, pending := f.service.attemptSettlements[f.id+"/"+record.ID]
	f.service.mu.Unlock()
	if pending || len(budget.requests) != 0 || len(budget.settlements) != 0 {
		t.Fatal("reconciliation retained acknowledged facts or changed budget")
	}
}

func TestReconcileAttemptPreservesDifferentDurableTerminalFacts(t *testing.T) {
	f, _, _, record := claimedAttemptTraffic(t)
	req := executedAttemptRequest(f.id, record)
	pending := contract.AttemptResult{Verdict: "not_reproduced", CompletionReason: "completed", Runs: record.Runs, CompletedRuns: record.Runs}
	if !f.service.retainAttemptSettlement(req, contract.AttemptCompleted, pending) {
		t.Fatal("valid pending facts were rejected")
	}
	saved, err := f.service.CompleteReproductionAttempt(context.Background(), CompleteAttemptRequest{AttemptRequest: AttemptRequest{Command: f.cmd("existing-terminal"), AttemptID: record.ID}, ClaimID: record.ClaimID, State: contract.AttemptInterrupted, Result: contract.AttemptResult{Verdict: "unknown", CompletionReason: "process_interrupted", Runs: record.Runs}})
	if err != nil {
		t.Fatal(err)
	}
	got, err := f.service.ReconcileReproductionAttempt(context.Background(), req)
	if got != nil || !errors.Is(err, contract.ErrConflict) {
		t.Fatal("different durable facts were replaced by pending facts", got, err)
	}
	after, err := f.service.GetReproductionAttempt(context.Background(), f.id, record.ID)
	if err != nil || !reflect.DeepEqual(saved, after) {
		t.Fatal("conflicting terminal history was rewritten", after, err)
	}
}

func TestReconcileAttemptValidatesExactClaimAndEpoch(t *testing.T) {
	f, ledger, budget, record := claimedAttemptTraffic(t)
	req := executedAttemptRequest(f.id, record)
	req.ClaimID = uuid.NewString()
	if _, err := f.service.ReconcileReproductionAttempt(context.Background(), req); !errors.Is(err, contract.ErrOwnership) {
		t.Fatal("foreign claim entered reconciliation", err)
	}
	ledger.mu.Lock()
	old := ledger.records[record.ID]
	old.Epoch = uuid.NewString()
	ledger.records[record.ID] = old
	ledger.mu.Unlock()
	if _, err := f.service.ReconcileReproductionAttempt(context.Background(), executedAttemptRequest(f.id, record)); !errors.Is(err, contract.ErrOwnership) {
		t.Fatal("old epoch entered same-process reconciliation", err)
	}
	if len(budget.requests) != 0 || len(budget.settlements) != 0 {
		t.Fatal("invalid reconciliation changed accounting")
	}
}

func TestReconcileAttemptFencesBindingBeforeTerminalWrite(t *testing.T) {
	f, _, budget, record := claimedAttemptTraffic(t)
	entered, allow := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(allow) })
	defer release()
	var reads atomic.Int32
	f.store.getHook = func() {
		if reads.Add(1) == 3 { // second journal read, after the registration fence
			close(entered)
			<-allow
		}
	}
	done := make(chan error, 1)
	go func() {
		_, err := f.service.ReconcileReproductionAttempt(context.Background(), executedAttemptRequest(f.id, record))
		done <- err
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("reconciliation did not reach the fenced journal read")
	}
	if bound, finish, err := f.service.BindReproductionTraffic(context.Background(), f.id, record.ID, record.ClaimID, nil); err == nil || bound != nil || finish != nil {
		if finish != nil {
			finish()
		}
		t.Fatal("binding registered between reconciliation observation and write", err)
	}
	release()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("fenced reconciliation did not finish")
	}
	if len(budget.requests) != 0 {
		t.Fatal("racing bind obtained a traffic permit")
	}
}

func TestReconcileAttemptShutdownDrainsAdmittedMetadata(t *testing.T) {
	f, ledger, _, record := claimedAttemptTraffic(t)
	store := &gatedExecutionStore{attemptMemoryStore: ledger, entered: make(chan struct{}), allow: make(chan struct{})}
	f.service.attempts = store
	release := sync.OnceFunc(func() { close(store.allow) })
	defer release()
	done := make(chan error, 1)
	go func() {
		_, err := f.service.ReconcileReproductionAttempt(context.Background(), executedAttemptRequest(f.id, record))
		done <- err
	}()
	select {
	case <-store.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("reconciliation did not reach metadata persistence")
	}
	f.service.BeginShutdown()
	select {
	case <-f.service.done:
		t.Fatal("shutdown discarded admitted reconciliation")
	default:
	}
	release()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal("shutdown prevented metadata-only settlement", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("admitted reconciliation did not settle")
	}
	closed, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := f.service.Close(closed); err != nil {
		t.Fatal(err)
	}
}

func TestReconcileAttemptAcknowledgesExactCommittedPendingFacts(t *testing.T) {
	f, _, _, record := claimedAttemptTraffic(t)
	req := executedAttemptRequest(f.id, record)
	result := contract.AttemptResult{Verdict: "not_reproduced", CompletionReason: "completed", Runs: record.Runs, CompletedRuns: record.Runs, Samples: []contract.AttemptSample{}}
	if !f.service.retainAttemptSettlement(req, contract.AttemptCompleted, result) {
		t.Fatal("valid pending facts were rejected")
	}
	saved, err := f.service.CompleteReproductionAttempt(context.Background(), CompleteAttemptRequest{AttemptRequest: AttemptRequest{Command: f.cmd("committed-exact-pending"), AttemptID: record.ID}, ClaimID: record.ClaimID, State: contract.AttemptCompleted, Result: result})
	if err != nil {
		t.Fatal(err)
	}
	got, err := f.service.ReconcileReproductionAttempt(context.Background(), req)
	if err != nil || !reflect.DeepEqual(saved, got) {
		t.Fatal("exact committed facts were treated as different after JSON round trip", got, err)
	}
	f.service.mu.Lock()
	_, pending := f.service.attemptSettlements[f.id+"/"+record.ID]
	f.service.mu.Unlock()
	if pending {
		t.Fatal("acknowledged durable facts remained pending")
	}
}

func TestRetainAttemptSettlementIsBoundedAndCannotReplaceFacts(t *testing.T) {
	f, _, _, record := claimedAttemptTraffic(t)
	req := executedAttemptRequest(f.id, record)
	result := contract.AttemptResult{Verdict: "not_reproduced", CompletionReason: "completed", Runs: record.Runs, CompletedRuns: record.Runs}
	for retry := 0; retry < 2; retry++ {
		if !f.service.retainAttemptSettlement(req, contract.AttemptCompleted, result) {
			t.Fatal("identical facts were not idempotent", retry)
		}
	}
	changed := result
	changed.Verdict, changed.MatchedRuns = "reproduced", 1
	if f.service.retainAttemptSettlement(req, contract.AttemptCompleted, changed) {
		t.Fatal("later producer replaced pending execution facts")
	}
	for i := 1; i < 128; i++ {
		req.AttemptID = uuid.NewString()
		if !f.service.retainAttemptSettlement(req, contract.AttemptCompleted, result) {
			t.Fatal("retention refused a slot inside its bound", i)
		}
	}
	req.AttemptID = uuid.NewString()
	if f.service.retainAttemptSettlement(req, contract.AttemptCompleted, result) {
		t.Fatal("pending execution facts exceeded their retention bound")
	}
}
