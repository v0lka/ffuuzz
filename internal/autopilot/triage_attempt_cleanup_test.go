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

func triageAttemptCleanupContext(t *testing.T, service *TaskService, timeout time.Duration) context.Context {
	t.Helper()
	_, finish, err := service.begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	lease := &controlLease{service: service}
	lease.active.Store(true)
	t.Cleanup(func() { lease.active.Store(false); cancel(); finish() })
	return context.WithValue(ctx, controlLeaseKey{}, lease)
}

func TestTriageAttemptCleanupSettlesOwnedOrphansWithoutExecution(t *testing.T) {
	for _, claimed := range []bool{false, true} {
		t.Run(map[bool]string{false: "reserved", true: "claimed"}[claimed], func(t *testing.T) {
			f, ledger, budget, host, binding, record := triageAttemptResultFixture(t, claimed)
			ledger.loseAcknowledgment = true
			ctx := triageAttemptCleanupContext(t, f.service, 5*time.Second)
			if err := host.cleanupAttempts(ctx, binding); err != nil {
				t.Fatal("owned metadata could not be cancelled/reconciled", err)
			}
			after, err := f.service.GetReproductionAttempt(ctx, f.id, record.ID)
			if err != nil || after.State != contract.AttemptCancelled || !after.CancelRequested || after.Result.Verdict != "unknown" || after.Owner != record.Owner || after.Source != record.Source || after.ClaimID != record.ClaimID {
				t.Fatal("cleanup invented a verdict or changed immutable ownership", after, err)
			}
			if len(budget.requests) != 0 || len(budget.settlements) != 0 {
				t.Fatal("cleanup dispatched or refunded traffic")
			}
			if err := host.cleanupAttempts(ctx, binding); err != nil {
				t.Fatal("repeated cleanup changed terminal history", err)
			}
			view, err := f.service.Get(ctx, f.id)
			if err != nil || stepHasWork(&view.Document, binding.StepID) {
				t.Fatal("resolved owned work retained active resource links", err)
			}
		})
	}
}

func TestTriageAttemptCleanupPreservesKnownFactsAndUsage(t *testing.T) {
	f, _, budget, host, binding, record := triageAttemptResultFixture(t, true)
	result := attemptHostNegativeResult(record.Runs)
	if !f.service.retainAttemptSettlement(executedAttemptRequest(f.id, record), contract.AttemptCompleted, result) {
		t.Fatal("bounded known outcome was not retained")
	}
	ctx := triageAttemptCleanupContext(t, f.service, 5*time.Second)
	if err := host.cleanupAttempts(ctx, binding); err != nil {
		t.Fatal("retained facts were not reconciled", err)
	}
	after, err := f.service.GetReproductionAttempt(ctx, f.id, record.ID)
	if err != nil || after.State != contract.AttemptCompleted || !after.CancelRequested || !attemptSettlementFactsEqual(after.Result, result) {
		t.Fatal("cancellation intent replaced an already known observation", after, err)
	}
	f.service.mu.Lock()
	_, pending := f.service.attemptSettlements[f.id+"/"+record.ID]
	f.service.mu.Unlock()
	if pending || len(budget.requests) != 0 || len(budget.settlements) != 0 {
		t.Fatal("cleanup retained acknowledged facts or changed traffic usage")
	}
}

func TestTriageAttemptCleanupCancelsPreparationAndWaitsForActualExit(t *testing.T) {
	f, _, budget, host, binding, record := triageAttemptResultFixture(t, false)
	entered, cancelled, allow := make(chan struct{}), make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(allow) })
	defer release()
	var consumers atomic.Int64
	host.attempts.ports.Prepare = func(ctx context.Context, _ contract.ReproductionAttempt) (AttemptRunner, error) {
		close(entered)
		<-ctx.Done()
		close(cancelled)
		<-allow
		return func(context.Context, int) (contract.AttemptResult, error) {
			consumers.Add(1)
			return attemptHostNegativeResult(record.Runs), nil
		}, nil
	}
	if _, err := host.attempts.Start(context.Background(), StartAttemptRequest{TaskID: f.id, AttemptID: record.ID}); err != nil {
		t.Fatal(err)
	}
	attemptHostAwait(t, entered, "owned attempt did not begin preparation")
	run := attemptHostRun(t, f.service, f.id, record.ID)
	ctx := triageAttemptCleanupContext(t, f.service, 5*time.Second)
	done := make(chan error, 1)
	go func() { done <- host.cleanupAttempts(ctx, binding) }()
	attemptHostAwait(t, cancelled, "role cleanup did not cancel its preparation")
	select {
	case err := <-done:
		t.Fatal("cleanup finished while preparation still owned I/O", err)
	default:
	}
	current, err := f.service.GetReproductionAttempt(ctx, f.id, record.ID)
	for err == nil && !current.CancelRequested && ctx.Err() == nil {
		select {
		case <-time.After(5 * time.Millisecond):
		case <-ctx.Done():
		}
		current, err = f.service.GetReproductionAttempt(ctx, f.id, record.ID)
	}
	if err != nil || current.State != contract.AttemptRunning || !current.CancelRequested {
		t.Fatal("cleanup manufactured terminal history before actual I/O exit", current, err)
	}
	release()
	attemptHostAwait(t, run.done, "owned attempt did not drain preparation and metadata")
	select {
	case err := <-done:
		if err != nil {
			t.Fatal("cleanup failed after actual work settled", err)
		}
	case <-ctx.Done():
		t.Fatal("cleanup did not finish after owner exit")
	}
	after, err := f.service.GetReproductionAttempt(ctx, f.id, record.ID)
	if err != nil || after.State != contract.AttemptCancelled || after.Result.Verdict != "unknown" || consumers.Load() != 0 || len(budget.requests) != 0 {
		t.Fatal("late preparation launched a consumer or gained a negative verdict", after, err, consumers.Load())
	}
}

func TestTriageAttemptCleanupWaitsForTerminalBindingRelease(t *testing.T) {
	f, _, _, host, binding, record := triageAttemptResultFixture(t, true)
	_, _, release := bindAttemptTraffic(t, f, record)
	record = triageAttemptComplete(t, f, record, contract.AttemptCompleted, attemptHostNegativeResult(record.Runs))
	ctx := triageAttemptCleanupContext(t, f.service, 5*time.Second)
	done := make(chan error, 1)
	go func() { done <- host.cleanupAttempts(ctx, binding) }()
	select {
	case err := <-done:
		t.Fatal("terminal journal row hid an active traffic binding", err)
	case <-time.After(20 * time.Millisecond):
	}
	release()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal("binding release did not let cleanup settle", err)
		}
	case <-ctx.Done():
		t.Fatal("cleanup did not observe traffic release")
	}
	after, err := f.service.GetReproductionAttempt(ctx, f.id, record.ID)
	if err != nil || !reflect.DeepEqual(record, after) {
		t.Fatal("cleanup rewrote terminal history", after, err)
	}
}

func TestTriageAttemptCleanupDeadlineLeavesUnresolvedWorkVisible(t *testing.T) {
	f, _, _, host, binding, record := triageAttemptResultFixture(t, true)
	key := f.id + "/" + record.ID
	f.service.mu.Lock()
	f.service.attemptRuns = map[string]*attemptLifecycle{key: {active: true, cancel: func() {}, done: make(chan struct{})}}
	f.service.mu.Unlock()
	defer func() { f.service.mu.Lock(); delete(f.service.attemptRuns, key); f.service.mu.Unlock() }()
	ctx := triageAttemptCleanupContext(t, f.service, 30*time.Millisecond)
	if err := host.cleanupAttempts(ctx, binding); !errors.Is(err, contract.ErrInterrupted) {
		t.Fatal("deadline claimed successful cleanup", err)
	}
	after, err := f.service.GetReproductionAttempt(context.Background(), f.id, record.ID)
	view, viewErr := f.service.Get(context.Background(), f.id)
	if err != nil || viewErr != nil || after.State != contract.AttemptRunning || !after.CancelRequested || after.Result.Verdict != "unknown" || !stepHasWork(&view.Document, binding.StepID) {
		t.Fatal("timed-out cleanup hid unresolved work or manufactured facts", after, err, viewErr)
	}
}

func TestTriageAttemptCleanupLeavesOtherDelegationUntouched(t *testing.T) {
	f, _, budget, host, binding, record := triageAttemptResultFixture(t, true)
	f.store.mu.Lock()
	view := f.store.docs[f.id]
	other := view.Document.Delegations[binding.DelegationID]
	other.ID = uuid.NewString()
	view.Document.Delegations[other.ID] = other
	f.store.docs[f.id] = view
	f.store.mu.Unlock()
	foreign, err := f.service.ReserveReproductionAttempt(context.Background(), ReserveAttemptRequest{Command: f.cmd("triage-cleanup/foreign-reservation"), DelegationID: other.ID, Source: record.Source, Runs: record.Runs})
	if err != nil {
		t.Fatal(err)
	}
	ctx := triageAttemptCleanupContext(t, f.service, 5*time.Second)
	if err := host.cleanupAttempts(ctx, binding); err != nil {
		t.Fatal(err)
	}
	after, err := f.service.GetReproductionAttempt(ctx, f.id, foreign.ID)
	if err != nil || !reflect.DeepEqual(foreign, after) || len(budget.requests) != 0 {
		t.Fatal("cleanup commandeered another delegation's attempt", after, err)
	}
}

type triageCleanupCancelFailure struct {
	*attemptMemoryStore
	failRead atomic.Bool
	failSave atomic.Bool
	failed   chan struct{}
}

func (s *triageCleanupCancelFailure) GetAttempt(ctx context.Context, task, id string) (*contract.ReproductionAttempt, error) {
	if s.failRead.CompareAndSwap(true, false) {
		close(s.failed)
		return nil, contract.ErrRoleUnavailable
	}
	return s.attemptMemoryStore.GetAttempt(ctx, task, id)
}

func (s *triageCleanupCancelFailure) SaveAttempt(ctx context.Context, write contract.AttemptWrite) (contract.Receipt, error) {
	if s.failSave.CompareAndSwap(true, false) {
		close(s.failed)
		return contract.Receipt{}, contract.ErrRoleUnavailable
	}
	return s.attemptMemoryStore.SaveAttempt(ctx, write)
}

func TestTriageAttemptCleanupCancelsLocalWorkWhenDurableCancellationFails(t *testing.T) {
	for _, mode := range []string{"read_before_callback", "save_before_commit"} {
		t.Run(mode, func(t *testing.T) {
			f, ledger, budget, host, binding, record := triageAttemptResultFixture(t, false)
			entered, cancelled, allow := make(chan struct{}), make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(allow) })
			defer release()
			host.attempts.ports.Prepare = func(ctx context.Context, _ contract.ReproductionAttempt) (AttemptRunner, error) {
				close(entered)
				<-ctx.Done()
				close(cancelled)
				<-allow
				return nil, ctx.Err()
			}
			if _, err := host.attempts.Start(context.Background(), StartAttemptRequest{TaskID: f.id, AttemptID: record.ID}); err != nil {
				t.Fatal(err)
			}
			attemptHostAwait(t, entered, "owned preparation did not begin")
			run := attemptHostRun(t, f.service, f.id, record.ID)

			// A separate delegation in the same task must keep its local work.
			f.store.mu.Lock()
			view := f.store.docs[f.id]
			other := view.Document.Delegations[binding.DelegationID]
			other.ID = uuid.NewString()
			view.Document.Delegations[other.ID] = other
			f.store.docs[f.id] = view
			f.store.mu.Unlock()
			foreign, err := f.service.ReserveReproductionAttempt(context.Background(), ReserveAttemptRequest{Command: f.cmd("triage-cleanup/failure-foreign"), DelegationID: other.ID, Source: record.Source, Runs: record.Runs})
			if err != nil {
				t.Fatal(err)
			}
			var foreignCancels atomic.Int64
			foreignKey := f.id + "/" + foreign.ID
			f.service.mu.Lock()
			f.service.attemptTraffic = map[string]*attemptTrafficBinding{foreignKey: {cancel: func() { foreignCancels.Add(1) }}}
			f.service.mu.Unlock()
			defer func() { f.service.mu.Lock(); delete(f.service.attemptTraffic, foreignKey); f.service.mu.Unlock() }()

			failure := &triageCleanupCancelFailure{attemptMemoryStore: ledger, failed: make(chan struct{})}
			failure.failRead.Store(mode == "read_before_callback")
			failure.failSave.Store(mode == "save_before_commit")
			f.service.attempts = failure
			ctx := triageAttemptCleanupContext(t, f.service, 5*time.Second)
			done := make(chan error, 1)
			go func() { done <- host.cleanupAttempts(ctx, binding) }()
			attemptHostAwait(t, cancelled, "journal failure prevented authorized local cancellation")
			attemptHostAwait(t, failure.failed, "cleanup did not encounter the injected storage failure")
			select {
			case err := <-done:
				t.Fatal("cleanup skipped the actual preparation exit", err)
			default:
			}
			current, err := ledger.GetAttempt(context.Background(), f.id, record.ID)
			if err != nil || current.State != contract.AttemptRunning || current.Result.Verdict != "unknown" || current.CancelRequested || !current.FinishedAt.IsZero() || foreignCancels.Load() != 0 {
				t.Fatal("failed durable cancellation invented a terminal result or cancelled foreign work", current, err, foreignCancels.Load())
			}
			release()
			attemptHostAwait(t, run.done, "cancelled owner did not exit and settle its factual outcome")
			select {
			case err := <-done:
				if err != nil {
					t.Fatal("cleanup did not reconcile after storage recovered", err)
				}
			case <-ctx.Done():
				t.Fatal("cleanup failed to observe recovered metadata")
			}
			after, err := ledger.GetAttempt(context.Background(), f.id, record.ID)
			foreignAfter, foreignErr := ledger.GetAttempt(context.Background(), f.id, foreign.ID)
			if err != nil || foreignErr != nil || after.State != contract.AttemptCancelled || after.Result.Verdict != "unknown" || after.Result.CompletedRuns != 0 || after.Result.MatchedRuns != 0 || after.Owner != record.Owner || after.Source != record.Source || !reflect.DeepEqual(foreign, foreignAfter) || foreignCancels.Load() != 0 || len(budget.requests) != 0 {
				t.Fatal("cleanup lost cancellation facts, changed ownership, or touched foreign work", after, err, foreignAfter, foreignErr, foreignCancels.Load())
			}
		})
	}
}
