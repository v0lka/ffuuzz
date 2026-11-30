package jobruntime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations/contract"
)

func submissionFixture(key string) Submission {
	return Submission{Operation: Operation{ID: key, Kind: "opaque", KeyHash: key, Fingerprint: key, Status: "QUEUED"}}
}

type quotaReconcileLedger struct {
	*MemoryLedger
	calls  atomic.Int32
	settle <-chan struct{}
}

func (l *quotaReconcileLedger) Claim(ctx context.Context, o Operation) (*Operation, bool, error) {
	switch l.calls.Add(1) {
	case 1:
		return nil, false, errors.New("lost acceptance acknowledgement")
	case 2:
		select {
		case <-l.settle:
			return nil, false, model.ErrStorageLimit
		case <-ctx.Done():
			return nil, false, ctx.Err()
		}
	default:
		return l.MemoryLedger.Claim(ctx, o)
	}
}

func TestRejectedReconciliationCannotDiscardAnAcceptedRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		settle := make(chan struct{})
		ledger := &quotaReconcileLedger{MemoryLedger: NewMemoryLedger(), settle: settle}
		c := New(Config{Ledger: ledger, EncodeResult: json.Marshal})
		defer func() { _ = c.Close(context.Background()) }()
		ctx := context.Background()
		first, retry := submissionFixture("same-key"), submissionFixture("same-key")
		retry.Operation.ID = "retry"
		var effects, releases atomic.Int32
		run := func(context.Context) (string, any, error) { effects.Add(1); return "done", nil, nil }
		release := func() { releases.Add(1) }
		if _, err := c.Submit(ctx, first, run, release); err == nil {
			t.Fatal("expected uncertain first claim")
		}
		synctest.Wait()
		if ledger.calls.Load() != 2 {
			t.Fatal("reconciliation did not start")
		}

		result := make(chan error, 1)
		go func() { _, err := c.Submit(ctx, retry, run, release); result <- err }()
		synctest.Wait()
		claimsWhileReconcileHeldKey := ledger.calls.Load()
		close(settle)
		if err := <-result; err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if claimsWhileReconcileHeldKey != 2 {
			t.Fatal("retry reached the ledger while reconciliation owned the key")
		}
		receipt, err := ledger.Get(ctx, retry.Operation.ID)
		if err != nil || receipt == nil || receipt.Status != "COMPLETED" || effects.Load() != 1 || releases.Load() != 2 {
			t.Fatalf("receipt=%+v effects=%d releases=%d error=%v", receipt, effects.Load(), releases.Load(), err)
		}
	})
}

type reconciliationCapacityLedger struct {
	*MemoryLedger
	mu       sync.Mutex
	attempts map[string]int
}

func (l *reconciliationCapacityLedger) Claim(ctx context.Context, o Operation) (*Operation, bool, error) {
	if o.KeyHash == "recoverable" {
		receipt, created, err := l.MemoryLedger.Claim(ctx, o)
		if created {
			return nil, false, errors.New("lost acknowledgement of a committed claim")
		}
		return receipt, created, err
	}
	l.mu.Lock()
	l.attempts[o.KeyHash]++
	first := l.attempts[o.KeyHash] == 1
	l.mu.Unlock()
	if first {
		return nil, false, errors.New("lost acknowledgement before quota was checked")
	}
	return nil, false, model.ErrStorageLimit
}

func (l *reconciliationCapacityLedger) Lookup(ctx context.Context, key string) (*Operation, error) {
	receipt, err := l.MemoryLedger.Lookup(ctx, key)
	if key == "recoverable" && receipt != nil {
		return nil, errors.New("initial receipt lookup failed")
	}
	return receipt, err
}

// Slow error reporting keeps worker capacity reserved until the callback returns.
func TestReconciliationCapacityCannotStrandCommittedClaims(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stalled := make(chan struct{})
		unblock := sync.OnceFunc(func() { close(stalled) })
		ledger := &reconciliationCapacityLedger{MemoryLedger: NewMemoryLedger(), attempts: make(map[string]int)}
		var logging, effects, leases atomic.Int32
		c := New(Config{Ledger: ledger, EncodeResult: json.Marshal, OnBackgroundError: func(err error) {
			if errors.Is(err, model.ErrStorageLimit) {
				logging.Add(1)
				<-stalled
			}
		}})
		defer func() { unblock(); _ = c.Close(context.Background()) }()
		ctx := context.Background()
		for i := range 80 {
			in := submissionFixture(fmt.Sprintf("stalled-%d", i))
			in.Control = i >= 64
			_, err := c.Submit(ctx, in, func(context.Context) (string, any, error) {
				t.Error("quota-rejected claim executed")
				return "", nil, nil
			})
			if err == nil || contract.PublicError(err).Code == "BUSY" {
				t.Fatalf("claim %d did not reach its reserved lane: %v", i, err)
			}
			synctest.Wait()
		}
		if logging.Load() != 80 {
			t.Fatalf("expected all quota errors to reach reporting, got %d", logging.Load())
		}

		in := submissionFixture("recoverable")
		run := func(context.Context) (string, any, error) { effects.Add(1); return "done", nil, nil }
		release := func() { leases.Add(1) }
		if _, err := c.Submit(ctx, in, run, release); contract.PublicError(err).Code != "BUSY" {
			t.Fatalf("saturated lane accepted a claim: %v", err)
		}
		if receipt, err := ledger.Get(ctx, in.Operation.ID); err != nil || receipt != nil {
			t.Fatalf("saturation must reject before committing: %+v %v", receipt, err)
		}

		unblock()
		synctest.Wait()
		if _, err := c.Submit(ctx, in, run, release); err == nil {
			t.Fatal("expected the injected ambiguous acknowledgement")
		}
		synctest.Wait()
		if receipt, err := ledger.Get(ctx, in.Operation.ID); err != nil || receipt == nil || receipt.Status != "COMPLETED" || effects.Load() != 1 || leases.Load() != 2 {
			t.Fatalf("receipt=%+v effects=%d leases=%d error=%v", receipt, effects.Load(), leases.Load(), err)
		}
	})
}

func TestClaimReconciliationReleasesInputsWhenShutdownClosesScheduling(t *testing.T) {
	c := New(Config{Ledger: NewMemoryLedger(), EncodeResult: json.Marshal})
	released := 0
	item, registered, err := c.registerSubmission(submissionFixture("pending"), nil, func() { released++ })
	if err != nil || !registered {
		t.Fatal("register pending claim", err)
	}
	c.BeginShutdown()
	c.reconcileClaim(item)
	if err := c.Close(context.Background()); err == nil || released != 1 {
		t.Fatalf("shutdown must report the unresolved receipt and release its inputs: %v releases=%d", err, released)
	}
}

type delayedClaimLedger struct {
	*MemoryLedger
	started chan struct{}
}

func (l delayedClaimLedger) Claim(ctx context.Context, _ Operation) (*Operation, bool, error) {
	close(l.started)
	<-ctx.Done()
	time.Sleep(time.Second)
	return nil, false, ctx.Err()
}

func (l delayedClaimLedger) Lookup(ctx context.Context, _ string) (*Operation, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestUncertainClaimLookupUsesRemainingShutdownBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ledger := delayedClaimLedger{NewMemoryLedger(), make(chan struct{})}
		c := New(Config{Ledger: ledger})
		ctx := context.Background()
		go func() {
			_, err := c.Submit(ctx, submissionFixture("uncertain-at-shutdown"), func(context.Context) (string, any, error) {
				t.Error("shutdown dispatched an uncertain claim")
				return "", nil, nil
			})
			if err == nil {
				t.Error("expected uncertain claim error")
			}
		}()
		<-ledger.started
		shutdown := time.Now()
		if err := c.Close(ctx); !errors.Is(err, context.DeadlineExceeded) || time.Since(shutdown) != 5*time.Second {
			t.Fatalf("claim lookup extended the shared shutdown budget: %v elapsed=%s", err, time.Since(shutdown))
		}
	})
}

type lostClaimLedger struct {
	*MemoryLedger
	lookupStarted chan struct{}
	finishLookup  chan struct{}
	lateCommit    bool
	pending       *Operation
}

func (l *lostClaimLedger) Claim(ctx context.Context, op Operation) (*Operation, bool, error) {
	if l.lateCommit {
		l.pending = &op
		return nil, false, errors.New("claim acknowledgement lost before the commit is visible")
	}
	if _, _, err := l.MemoryLedger.Claim(ctx, op); err != nil {
		return nil, false, err
	}
	return nil, false, errors.New("claim committed but acknowledgment lost")
}

func (l *lostClaimLedger) Lookup(ctx context.Context, key string) (*Operation, error) {
	if l.lookupStarted == nil {
		return l.MemoryLedger.Lookup(ctx, key)
	}
	started := l.lookupStarted
	l.lookupStarted = nil
	// Capture the first snapshot before shutdown, then commit before returning it.
	if l.pending != nil {
		observed, err := l.MemoryLedger.Lookup(ctx, key)
		close(started)
		<-l.finishLookup
		if _, _, commitErr := l.MemoryLedger.Claim(ctx, *l.pending); commitErr != nil {
			return nil, commitErr
		}
		return observed, err
	}
	close(started)
	select {
	case <-l.finishLookup:
		return l.MemoryLedger.Lookup(ctx, key)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestClaimLookupInProgressSurvivesShutdown(t *testing.T) {
	for _, tc := range []struct {
		name string
		late bool
	}{{"visible commit", false}, {"commit after first snapshot", true}} {
		t.Run(tc.name, func(t *testing.T) { checkClaimLookupInProgress(t, tc.late) })
	}
}

func checkClaimLookupInProgress(t *testing.T, late bool) {
	synctest.Test(t, func(t *testing.T) {
		started := make(chan struct{})
		ledger := &lostClaimLedger{MemoryLedger: NewMemoryLedger(), lookupStarted: started, finishLookup: make(chan struct{}), lateCommit: late}
		c := New(Config{Ledger: ledger})
		ctx := context.Background()
		in := submissionFixture("claim-read-in-progress")
		go func() {
			_, _ = c.Submit(ctx, in, func(context.Context) (string, any, error) {
				t.Error("shutdown dispatched an uncertain claim")
				return "", nil, nil
			})
		}()
		<-started
		c.BeginShutdown()
		synctest.Wait()
		close(ledger.finishLookup)
		if err := c.Close(ctx); err != nil {
			t.Fatal(err)
		}
		receipt, err := ledger.Get(ctx, in.Operation.ID)
		if err != nil || receipt == nil || receipt.Status != "INTERRUPTED" || receipt.ErrorCode != "SHUTDOWN" {
			t.Fatalf("shutdown left the receipt unresolved: %+v, %v", receipt, err)
		}
	})
}

type interruptedBackgroundClaim struct {
	*MemoryLedger
	background chan struct{}
	claims     atomic.Int32
	reads      atomic.Int32
	between    bool
	onFirst    func()
}

func (l *interruptedBackgroundClaim) Claim(ctx context.Context, o Operation) (*Operation, bool, error) {
	if l.claims.Add(1) == 1 {
		if _, _, err := l.MemoryLedger.Claim(ctx, o); err != nil {
			return nil, false, err
		}
		if l.onFirst != nil {
			l.onFirst()
		}
		return nil, false, errors.New("lost commit acknowledgement")
	}
	close(l.background)
	if l.between {
		return nil, false, errors.New("temporary claim failure before the retry wait")
	}
	<-ctx.Done()
	return nil, false, ctx.Err()
}

func (l *interruptedBackgroundClaim) Lookup(ctx context.Context, key string) (*Operation, error) {
	if l.reads.Add(1) == 1 {
		return nil, errors.New("initial read unavailable")
	}
	return l.MemoryLedger.Lookup(ctx, key)
}

func TestBackgroundClaimSettlesCommittedReceiptDuringShutdown(t *testing.T) {
	for _, tc := range []struct {
		name    string
		between bool
		before  bool
	}{{name: "during claim"}, {name: "between attempts", between: true}, {name: "before registration", before: true}} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx := context.Background()
				ledger := &interruptedBackgroundClaim{MemoryLedger: NewMemoryLedger(), background: make(chan struct{}), between: tc.between}
				c := New(Config{Ledger: ledger})
				expectedClaims := int32(2)
				if tc.before {
					ledger.onFirst = c.BeginShutdown
					expectedClaims = 1
				}
				in := submissionFixture("background-claim-at-shutdown")
				_, err := c.Submit(ctx, in, func(context.Context) (string, any, error) {
					t.Error("shutdown dispatched an uncertain claim")
					return "", nil, nil
				})
				if err == nil {
					t.Fatal("expected uncertain claim")
				}
				if !tc.before {
					<-ledger.background
				}
				synctest.Wait()
				if err := c.Close(ctx); err != nil {
					t.Fatal(err)
				}
				row, err := ledger.Get(ctx, in.Operation.ID)
				if err != nil || row == nil || row.Status != "INTERRUPTED" || row.ErrorCode != "SHUTDOWN" || ledger.claims.Load() != expectedClaims {
					t.Fatalf("shutdown did not settle the receipt with a read: %+v %v", row, err)
				}
			})
		})
	}
}

type unavailableTerminalLedger struct{ *MemoryLedger }

func (l unavailableTerminalLedger) Update(context.Context, Operation) error {
	return errors.New("terminal receipt storage unavailable")
}

func TestRejectedDispatchReleasesInputsBeforeTerminalReconciliation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ledger := unavailableTerminalLedger{NewMemoryLedger()}
		c := New(Config{Ledger: ledger, EncodeResult: json.Marshal})
		defer func() { _ = c.Close(context.Background()) }()
		for i := range 8 {
			if err := c.Tasks.Start("operation", fmt.Sprint(i), 8, time.Time{}, func(ctx context.Context) { <-ctx.Done() }); err != nil {
				t.Fatal(err)
			}
		}
		var released atomic.Int32
		in := submissionFixture("pending-terminal")
		in.Prepare = func(ctx context.Context, _ Operation) (context.Context, error) {
			t.Error("a rejected dispatch ran preparation")
			return ctx, nil
		}
		_, err := c.Submit(context.Background(), in, func(context.Context) (string, any, error) {
			t.Error("dispatch exceeded the effect limit")
			return "", nil, nil
		}, func() { released.Add(1) })
		if err == nil || released.Load() != 1 {
			t.Fatalf("expected rejected dispatch to release its inputs: %v releases=%d", err, released.Load())
		}
		c.submissionsMu.Lock()
		item := c.submissions[in.Operation.KeyHash]
		retainsInputs := item == nil || item.run != nil || item.prepare != nil
		c.submissionsMu.Unlock()
		if retainsInputs {
			t.Fatal("terminal reconciliation must retain only the receipt")
		}
		if err := c.Close(context.Background()); err == nil || released.Load() != 1 {
			t.Fatalf("shutdown must report only the unresolved receipt: %v releases=%d", err, released.Load())
		}
	})
}

type terminalDrainLedger struct {
	*MemoryLedger
	available atomic.Bool
	attempts  atomic.Int32
	block     bool
}

func (l *terminalDrainLedger) Update(ctx context.Context, o Operation) error {
	if !o.State().Terminal() {
		return l.MemoryLedger.Update(ctx, o)
	}
	l.attempts.Add(1)
	if l.available.Load() {
		return l.MemoryLedger.Update(ctx, o)
	}
	if l.block {
		<-ctx.Done()
		return ctx.Err()
	}
	return errors.New("terminal receipt storage temporarily unavailable")
}

func TestTerminalReceiptReconcilesDuringShutdown(t *testing.T) {
	for _, outcomeDuringShutdown := range []bool{false, true} {
		name := "outcome before shutdown"
		if outcomeDuringShutdown {
			name = "outcome during shutdown"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ledger := &terminalDrainLedger{MemoryLedger: NewMemoryLedger()}
				c := New(Config{Ledger: ledger, EncodeResult: json.Marshal})
				started, returned := make(chan struct{}), make(chan struct{})
				returnOutcome := sync.OnceFunc(func() { close(returned) })
				ctx := context.Background()
				defer func() { returnOutcome(); _ = c.Close(ctx) }()
				in := submissionFixture("known-outcome")
				var effects, releases atomic.Int32
				if _, err := c.Submit(ctx, in, func(context.Context) (string, any, error) {
					effects.Add(1)
					close(started)
					<-returned
					return "saved-resource", "known result", nil
				}, func() { releases.Add(1) }); err != nil {
					t.Fatal(err)
				}
				<-started
				if outcomeDuringShutdown {
					c.BeginShutdown()
				}
				returnOutcome()
				synctest.Wait()
				if ledger.attempts.Load() < 6 || releases.Load() != 1 {
					t.Fatalf("terminal retry=%d input releases=%d", ledger.attempts.Load(), releases.Load())
				}
				c.BeginShutdown()
				time.AfterFunc(200*time.Millisecond, func() { ledger.available.Store(true) })
				if err := c.Close(ctx); err != nil {
					t.Fatal("shutdown abandoned the known outcome", err)
				}
				receipt, err := ledger.Get(ctx, in.Operation.ID)
				if err != nil || receipt == nil || receipt.Status != "COMPLETED" || receipt.ResourceID != "saved-resource" || string(receipt.Result) != `"known result"` || effects.Load() != 1 {
					t.Fatalf("receipt=%+v effects=%d error=%v", receipt, effects.Load(), err)
				}
			})
		})
	}
}

func TestTerminalReceiptWriteUsesRemainingShutdownBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ledger := &terminalDrainLedger{MemoryLedger: NewMemoryLedger(), block: true}
		c := New(Config{Ledger: ledger, EncodeResult: json.Marshal})
		ctx := context.Background()
		started, returned := make(chan struct{}), make(chan struct{})
		returnOutcome := sync.OnceFunc(func() { close(returned) })
		defer func() { returnOutcome(); _ = c.Close(ctx) }()
		in := submissionFixture("late-outcome")
		if _, err := c.Submit(ctx, in, func(context.Context) (string, any, error) {
			close(started)
			<-returned
			return "saved-resource", nil, nil
		}); err != nil {
			t.Fatal(err)
		}
		<-started
		shutdown := time.Now()
		c.BeginShutdown()
		time.Sleep(4 * time.Second)
		returnOutcome()
		if err := c.Close(ctx); !errors.Is(err, context.DeadlineExceeded) || time.Since(shutdown) != 5*time.Second {
			t.Fatalf("terminal write extended the shared shutdown budget: %v elapsed=%s", err, time.Since(shutdown))
		}
		if ledger.attempts.Load() != 1 {
			t.Fatalf("terminal writes after the shared deadline: %d", ledger.attempts.Load())
		}
	})
}

type transitionLedger struct {
	*MemoryLedger
	running atomic.Bool
}

func (l *transitionLedger) Update(ctx context.Context, o Operation) error {
	if o.Status == "RUNNING" {
		l.running.Store(true)
	}
	return l.MemoryLedger.Update(ctx, o)
}

func awaitReceipt(t *testing.T, ledger Ledger, id string) *Operation {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	for {
		o, err := ledger.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if o != nil && o.Status != "QUEUED" && o.Status != "RUNNING" {
			return o
		}
		select {
		case <-ctx.Done():
			t.Fatal("receipt did not settle")
		case <-time.After(time.Millisecond):
		}
	}
}

// Scheduling follows the submitted policy even when every command has the same opaque name.
func TestExplicitControlPolicyKeepsCapacityAndPreparedContext(t *testing.T) {
	ledger := NewMemoryLedger()
	c := New(Config{Ledger: ledger, EncodeResult: json.Marshal})
	defer func() { _ = c.Close(context.Background()) }()
	started := make(chan struct{}, 8)
	for i := range 8 {
		_, err := c.Submit(context.Background(), submissionFixture(fmt.Sprint(i)), func(ctx context.Context) (string, any, error) {
			started <- struct{}{}
			<-ctx.Done()
			return "", nil, ctx.Err()
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for range 8 {
		select {
		case <-started:
		case <-time.After(3 * time.Second):
			t.Fatal("ordinary work did not start")
		}
	}
	type preparedKey struct{}
	in := submissionFixture("control")
	in.Control = true
	in.Prepare = func(ctx context.Context, o Operation) (context.Context, error) {
		return context.WithValue(ctx, preparedKey{}, o.ID), nil
	}
	_, err := c.Submit(context.Background(), in, func(ctx context.Context) (string, any, error) {
		if ctx.Value(preparedKey{}) != in.Operation.ID {
			t.Error("prepared context did not reach the effect")
		}
		return "resource", nil, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if o := awaitReceipt(t, ledger, in.Operation.ID); o.Status != "COMPLETED" || o.ResourceID != "resource" {
		t.Fatal(o)
	}
}

// A subject guard may reject accepted work without publishing RUNNING or executing its effect.
func TestPreparationFailureSettlesReceiptBeforeExecution(t *testing.T) {
	ledger := &transitionLedger{MemoryLedger: NewMemoryLedger()}
	c := New(Config{Ledger: ledger, EncodeResult: json.Marshal})
	defer func() { _ = c.Close(context.Background()) }()
	in := submissionFixture("guarded")
	in.Prepare = func(context.Context, Operation) (context.Context, error) {
		return nil, contract.Fail("CANCELED", "canceled before preparation", contract.KindCanceled)
	}
	_, err := c.Submit(context.Background(), in, func(context.Context) (string, any, error) {
		t.Error("rejected work executed")
		return "", nil, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if o := awaitReceipt(t, ledger, in.Operation.ID); o.Status != "FAILED" || o.ErrorCode != "CANCELED" {
		t.Fatal(o)
	}
	if ledger.running.Load() {
		t.Fatal("rejected work published RUNNING")
	}
}

type stalledClaimLedger struct {
	*MemoryLedger
	release <-chan struct{}
}

func (l *stalledClaimLedger) Claim(ctx context.Context, o Operation) (*Operation, bool, error) {
	if o.KeyHash != "reserved-control" {
		select {
		case <-l.release:
		case <-ctx.Done():
			return nil, false, ctx.Err()
		}
	}
	return l.MemoryLedger.Claim(ctx, o)
}

// Duplicate callers are bounded before their shared key lock; stop keeps its own lane.
func TestAcceptanceBoundsWaitersBeforeKeyLock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		ledger := &stalledClaimLedger{NewMemoryLedger(), release}
		c := New(Config{Ledger: ledger, EncodeResult: json.Marshal})
		defer func() { _ = c.Close(context.Background()) }()
		results := make(chan error, 100)
		var effects atomic.Int32
		for range 100 {
			go func() {
				_, err := c.Submit(context.Background(), submissionFixture("same-key"), func(context.Context) (string, any, error) { effects.Add(1); return "done", nil, nil })
				results <- err
			}()
		}
		synctest.Wait()
		if len(results) != 36 {
			t.Fatal("acceptance waiters escaped the bound", len(results))
		}
		for range 36 {
			if err := <-results; contract.PublicError(err).Code != "BUSY" {
				t.Fatal("overload not reported as BUSY", err)
			}
		}
		in := submissionFixture("reserved-control")
		in.Control = true
		if _, err := c.Submit(context.Background(), in, func(context.Context) (string, any, error) { return "stopped", nil, nil }); err != nil {
			t.Fatal("bulk admission blocked stop", err)
		}
		close(release)
		for range 64 {
			if err := <-results; err != nil {
				t.Fatal(err)
			}
		}
		synctest.Wait()
		if effects.Load() != 1 {
			t.Fatal("duplicate callers repeated effects", effects.Load())
		}
	})
}
