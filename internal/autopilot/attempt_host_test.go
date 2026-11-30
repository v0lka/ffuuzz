package autopilot

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/traffic"
	"github.com/google/uuid"
)

func reservedAttemptHost(t *testing.T) (fixture, *attemptMemoryStore, *admissionStore, *contract.ReproductionAttempt) {
	t.Helper()
	f, ledger, budget, request := attemptTrafficFoundation(t)
	request.Runs = 3
	record, err := f.service.ReserveReproductionAttempt(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	return f, ledger, budget, record
}

func attemptHostAwait(t *testing.T, signal <-chan struct{}, reason string) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(5 * time.Second):
		t.Fatal(reason)
	}
}

func attemptHostRun(t *testing.T, service *TaskService, task, attempt string) *attemptLifecycle {
	t.Helper()
	service.mu.Lock()
	run := service.attemptRuns[task+"/"+attempt]
	service.mu.Unlock()
	if run == nil {
		t.Fatal("accepted attempt has no owned lifecycle")
	}
	return run
}

func attemptHostNegativeResult(runs int) contract.AttemptResult {
	return contract.AttemptResult{Verdict: "not_reproduced", CompletionReason: "completed", Runs: runs, CompletedRuns: runs}
}

func TestAttemptHostConcurrentStartPreparesAndConsumesOnce(t *testing.T) {
	f, ledger, budget, record := reservedAttemptHost(t)
	entered, allow := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(allow) })
	defer release()
	var preparations, consumers atomic.Int64
	host, err := NewAttemptHost(f.service, AttemptPorts{Prepare: func(ctx context.Context, selected contract.ReproductionAttempt) (AttemptRunner, error) {
		if preparations.Add(1) == 1 {
			close(entered)
		}
		<-allow
		if selected.ID != record.ID || selected.Owner != record.Owner || selected.Source != record.Source || selected.State != contract.AttemptRunning || selected.ClaimID == "" {
			return nil, contract.ErrPermission
		}
		return func(bound context.Context, runs int) (contract.AttemptResult, error) {
			consumers.Add(1)
			if traffic.HTTPGuardFromContext(bound) == nil {
				return contract.AttemptResult{}, contract.ErrPermission
			}
			return attemptHostNegativeResult(runs), nil
		}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	req := StartAttemptRequest{TaskID: f.id, AttemptID: record.ID}
	const count = 16
	start := make(chan struct{})
	results := make(chan error, count)
	for i := 0; i < count; i++ {
		go func() {
			<-start
			_, err := host.Start(context.Background(), req)
			results <- err
		}()
	}
	close(start)
	for i := 0; i < count; i++ {
		select {
		case err := <-results:
			if err != nil {
				t.Fatal("concurrent observer did not reuse the accepted lifecycle", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("start waited for preparation to finish")
		}
	}
	attemptHostAwait(t, entered, "lifecycle did not prepare its claimed input")
	run := attemptHostRun(t, f.service, f.id, record.ID)
	release()
	attemptHostAwait(t, run.done, "lifecycle did not settle its consumer result")
	saved, err := ledger.GetAttempt(context.Background(), f.id, record.ID)
	if err != nil || saved.State != contract.AttemptCompleted || saved.Result.Verdict != "not_reproduced" || preparations.Load() != 1 || consumers.Load() != 1 || saved.Owner != record.Owner || saved.Source != record.Source {
		t.Fatal("concurrent start repeated work or lost factual ownership", saved, err, preparations.Load(), consumers.Load())
	}
	repeat, err := host.Start(context.Background(), req)
	if err != nil || !reflect.DeepEqual(saved, repeat) || preparations.Load() != 1 || consumers.Load() != 1 || len(budget.requests) != 0 {
		t.Fatal("terminal observation restarted work", repeat, err)
	}
}

func TestAttemptHostTerminalObservationClearsAcknowledgedPendingFactsAndTombstone(t *testing.T) {
	f, ledger, budget, record := claimedAttemptTraffic(t)
	result := attemptHostNegativeResult(record.Runs)
	completed, err := f.service.CompleteReproductionAttempt(context.Background(), CompleteAttemptRequest{
		AttemptRequest: AttemptRequest{Command: f.cmd("host-terminal-before-pending-cleanup"), AttemptID: record.ID},
		ClaimID:        record.ClaimID, State: contract.AttemptCompleted, Result: result,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !f.service.retainAttemptSettlement(executedAttemptRequest(f.id, record), contract.AttemptCompleted, result) {
		t.Fatal("matching facts could not be retained")
	}
	key := f.id + "/" + record.ID
	f.service.mu.Lock()
	f.service.attemptTraffic = map[string]*attemptTrafficBinding{key: {cancel: func() {}}}
	f.service.mu.Unlock()
	f.service.markTrafficUncertain(f.id)
	before, err := f.store.Get(context.Background(), f.id)
	if err != nil {
		t.Fatal(err)
	}
	var preparations, consumers atomic.Int64
	host, err := NewAttemptHost(f.service, AttemptPorts{Prepare: func(context.Context, contract.ReproductionAttempt) (AttemptRunner, error) {
		preparations.Add(1)
		return func(context.Context, int) (contract.AttemptResult, error) {
			consumers.Add(1)
			return contract.AttemptResult{}, nil
		}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	observed, err := host.Start(context.Background(), StartAttemptRequest{TaskID: f.id, AttemptID: record.ID})
	if err != nil || !reflect.DeepEqual(completed, observed) {
		t.Fatal("terminal observation changed committed facts", observed, err)
	}
	f.service.mu.Lock()
	_, pending := f.service.attemptSettlements[key]
	_, tombstone := f.service.attemptTraffic[key]
	f.service.mu.Unlock()
	if pending || tombstone || preparations.Load() != 0 || consumers.Load() != 0 || len(budget.requests) != 0 || !f.service.trafficTaskUncertain(f.id) {
		t.Fatal("terminal observation retained acknowledged metadata, executed work or cleared uncertainty", pending, tombstone, preparations.Load(), consumers.Load())
	}
	saved, err := ledger.GetAttempt(context.Background(), f.id, record.ID)
	after, viewErr := f.store.Get(context.Background(), f.id)
	if err != nil || viewErr != nil || !reflect.DeepEqual(completed, saved) || !reflect.DeepEqual(before, after) {
		t.Fatal("local cleanup rewrote durable terminal history", saved, err, viewErr)
	}
}

func TestAttemptHostPreparationCancellationWaitsForActualExit(t *testing.T) {
	for _, mode := range []string{"cancel", "stop", "shutdown"} {
		t.Run(mode, func(t *testing.T) {
			f, ledger, budget, record := reservedAttemptHost(t)
			entered, cancelled, allow := make(chan struct{}), make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(allow) })
			defer release()
			var consumers atomic.Int64
			host, err := NewAttemptHost(f.service, AttemptPorts{Prepare: func(ctx context.Context, _ contract.ReproductionAttempt) (AttemptRunner, error) {
				close(entered)
				<-ctx.Done()
				close(cancelled)
				<-allow
				// A misbehaving preparer may still return a runner after cancellation.
				return func(context.Context, int) (contract.AttemptResult, error) {
					consumers.Add(1)
					return contract.AttemptResult{}, nil
				}, nil
			}})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := host.Start(context.Background(), StartAttemptRequest{TaskID: f.id, AttemptID: record.ID}); err != nil {
				t.Fatal(err)
			}
			attemptHostAwait(t, entered, "accepted lifecycle did not enter preparation")
			run := attemptHostRun(t, f.service, f.id, record.ID)
			switch mode {
			case "cancel":
				if _, err := f.service.CancelReproductionAttempt(context.Background(), AttemptRequest{Command: f.cmd("host-cancel-preparation"), AttemptID: record.ID}); err != nil {
					t.Fatal(err)
				}
			case "stop":
				if result, err := f.service.Stop(context.Background(), f.cmd("host-stop-preparation")); err != nil || !result.Accepted {
					t.Fatal("Stop was not accepted", result, err)
				}
			case "shutdown":
				f.service.BeginShutdown()
			}
			// Observe command-driven cancellation before Close can mask it.
			attemptHostAwait(t, cancelled, "accepted command did not cancel preparation")
			retained, err := ledger.GetAttempt(context.Background(), f.id, record.ID)
			if err != nil || retained.State != contract.AttemptRunning || retained.Result.Verdict != "unknown" || !retained.FinishedAt.IsZero() {
				t.Fatal("preparation was terminalized before actual exit", retained, err)
			}
			shutdown := make(chan error, 1)
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				shutdown <- f.service.Close(ctx)
			}()
			select {
			case err := <-shutdown:
				t.Fatal("shutdown did not wait for preparation to exit", err)
			default:
			}
			release()
			attemptHostAwait(t, run.done, "cancelled preparation did not settle")
			if err := <-shutdown; err != nil {
				t.Fatal(err)
			}
			saved, err := ledger.GetAttempt(context.Background(), f.id, record.ID)
			if err != nil || saved.State != contract.AttemptCancelled || saved.Result.Verdict != "unknown" || saved.Result.CompletionReason != "cancelled" || saved.Result.ErrorCode != "CANCELLED" || saved.Owner != record.Owner || saved.Source != record.Source || consumers.Load() != 0 || len(budget.requests) != 0 || len(budget.settlements) != 0 {
				t.Fatal("cancelled preparation dispatched work or lost its unknown outcome", saved, err, consumers.Load())
			}
		})
	}
}

type attemptHostClaimGate struct {
	*attemptMemoryStore
	entered, allow chan struct{}
	once           sync.Once
}

func (s *attemptHostClaimGate) SaveAttempt(ctx context.Context, write contract.AttemptWrite) (contract.Receipt, error) {
	if write.ExpectedState == contract.AttemptReserved && write.Attempt.State == contract.AttemptRunning {
		s.once.Do(func() { close(s.entered) })
		select {
		case <-s.allow:
		case <-ctx.Done():
			return contract.Receipt{}, ctx.Err()
		}
	}
	return s.attemptMemoryStore.SaveAttempt(ctx, write)
}

func TestAttemptHostClaimAndBindingCannotBeStolen(t *testing.T) {
	f, ledger, _, record := reservedAttemptHost(t)
	gate := &attemptHostClaimGate{attemptMemoryStore: ledger, entered: make(chan struct{}), allow: make(chan struct{})}
	f.service.attempts = gate
	releaseClaim := sync.OnceFunc(func() { close(gate.allow) })
	defer releaseClaim()
	preparing, allow := make(chan struct{}), make(chan struct{})
	releasePreparation := sync.OnceFunc(func() { close(allow) })
	defer releasePreparation()
	host, err := NewAttemptHost(f.service, AttemptPorts{Prepare: func(context.Context, contract.ReproductionAttempt) (AttemptRunner, error) {
		close(preparing)
		<-allow
		return func(_ context.Context, runs int) (contract.AttemptResult, error) {
			return attemptHostNegativeResult(runs), nil
		}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := host.Start(context.Background(), StartAttemptRequest{TaskID: f.id, AttemptID: record.ID}); err != nil {
		t.Fatal(err)
	}
	attemptHostAwait(t, gate.entered, "managed claim did not reach storage")
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if stolen, err := f.service.ClaimReproductionAttempt(ctx, AttemptRequest{Command: f.cmd("raw-claim-during-managed-start"), AttemptID: record.ID}); stolen != nil || !errors.Is(err, contract.ErrConflict) {
		t.Fatal("raw claim competed with the registered lifecycle", stolen, err)
	}
	releaseClaim()
	attemptHostAwait(t, preparing, "managed claim did not reach preparation")
	run := attemptHostRun(t, f.service, f.id, record.ID)
	claimed, err := ledger.GetAttempt(context.Background(), f.id, record.ID)
	if err != nil {
		t.Fatal(err)
	}
	bound, release, err := f.service.BindReproductionTraffic(context.Background(), f.id, record.ID, claimed.ClaimID, nil)
	if release != nil {
		release()
	}
	if bound != nil || !errors.Is(err, contract.ErrConflict) {
		t.Fatal("raw binding stole the managed claim", err)
	}
	var stolenConsumers atomic.Int64
	if _, err := f.service.ExecuteReproductionAttempt(context.Background(), executedAttemptRequest(f.id, claimed), func(context.Context, int) (contract.AttemptResult, error) {
		stolenConsumers.Add(1)
		return contract.AttemptResult{}, nil
	}); !errors.Is(err, contract.ErrConflict) || stolenConsumers.Load() != 0 {
		t.Fatal("raw executor consumed the managed claim", err)
	}
	releasePreparation()
	attemptHostAwait(t, run.done, "managed lifecycle did not finish after interference was rejected")
	saved, err := ledger.GetAttempt(context.Background(), f.id, record.ID)
	if err != nil || saved.State != contract.AttemptCompleted || saved.ClaimID != claimed.ClaimID {
		t.Fatal("rejected interference changed the managed claim", saved, err)
	}
}

func TestAttemptHostRefusesTombstonesAndCombinedAdmissionLimit(t *testing.T) {
	for _, mode := range []string{"tombstone", "active_limit", "pending_limit", "combined_limit"} {
		t.Run(mode, func(t *testing.T) {
			f, ledger, _, record := reservedAttemptHost(t)
			f.service.mu.Lock()
			expected := contract.ErrLimit
			if mode == "tombstone" {
				expected = contract.ErrConflict
				f.service.attemptTraffic = map[string]*attemptTrafficBinding{f.id + "/" + record.ID: {cancel: func() {}}}
			} else {
				active, pending := 128, 0
				switch mode {
				case "pending_limit":
					active, pending = 0, 128
				case "combined_limit":
					active, pending = 64, 64
				}
				f.service.attemptRuns = map[string]*attemptLifecycle{}
				f.service.attemptSettlements = map[string]pendingAttemptSettlement{}
				for i := 0; i < active; i++ {
					f.service.attemptRuns[uuid.NewString()] = &attemptLifecycle{cancel: func() {}}
				}
				for i := 0; i < pending; i++ {
					f.service.attemptSettlements[uuid.NewString()] = pendingAttemptSettlement{}
				}
			}
			f.service.mu.Unlock()
			var preparations atomic.Int64
			host, err := NewAttemptHost(f.service, AttemptPorts{Prepare: func(context.Context, contract.ReproductionAttempt) (AttemptRunner, error) {
				preparations.Add(1)
				return nil, nil
			}})
			if err != nil {
				t.Fatal(err)
			}
			if got, err := host.Start(context.Background(), StartAttemptRequest{TaskID: f.id, AttemptID: record.ID}); got != nil || !errors.Is(err, expected) {
				t.Fatal("start bypassed its registration fence", got, err)
			}
			saved, err := ledger.GetAttempt(context.Background(), f.id, record.ID)
			if err != nil || !reflect.DeepEqual(record, saved) || preparations.Load() != 0 {
				t.Fatal("refused admission changed the reservation", saved, err)
			}
		})
	}
}

func TestAttemptHostConstructorAndPreparationFailuresAreSafe(t *testing.T) {
	if host, err := NewAttemptHost(nil, AttemptPorts{Prepare: func(context.Context, contract.ReproductionAttempt) (AttemptRunner, error) { return nil, nil }}); host != nil || !errors.Is(err, contract.ErrInvalid) {
		t.Fatal("nil service accepted", host, err)
	}
	for _, mode := range []string{"missing_port", "panic", "nil_runner", "private_error"} {
		t.Run(mode, func(t *testing.T) {
			f, ledger, budget, record := reservedAttemptHost(t)
			ports := AttemptPorts{}
			if mode != "missing_port" {
				ports.Prepare = func(context.Context, contract.ReproductionAttempt) (AttemptRunner, error) {
					if mode == "panic" {
						panic("PRIVATE preparation panic")
					}
					if mode == "private_error" {
						return nil, errors.New("PRIVATE preparation error")
					}
					return nil, nil
				}
			}
			host, err := NewAttemptHost(f.service, ports)
			if mode == "missing_port" {
				if host != nil || !errors.Is(err, contract.ErrInvalid) {
					t.Fatal("missing preparer accepted", host, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := host.Start(context.Background(), StartAttemptRequest{TaskID: f.id, AttemptID: record.ID}); err != nil {
				t.Fatal(err)
			}
			got, err := f.service.WaitReproductionAttempt(context.Background(), WaitAttemptRequest{TaskID: f.id, AttemptID: record.ID, Wait: 5 * time.Second})
			if err != nil || got == nil || got.State != contract.AttemptFailed || got.Result.Verdict != "unknown" || got.Result.CompletionReason != "failed" || got.Result.ErrorCode != "EXECUTION_FAILED" || got.Source != record.Source || got.Owner != record.Owner || len(budget.requests) != 0 {
				t.Fatal("preparation failure leaked work or manufactured an observation", got, err)
			}
			saved, err := ledger.GetAttempt(context.Background(), f.id, record.ID)
			raw, jsonErr := json.Marshal(saved)
			if err != nil || jsonErr != nil || strings.Contains(string(raw), "PRIVATE") || !contract.ValidAttemptResult(saved.State, saved.Runs, saved.Result) {
				t.Fatal("raw preparation failure escaped into durable history", err, jsonErr)
			}
		})
	}
}
