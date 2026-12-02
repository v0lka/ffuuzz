package operations

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type lostClaimAckLedger struct {
	*MemoryLedger
	lost       atomic.Bool
	hideLookup bool
}

func (l *lostClaimAckLedger) Claim(ctx context.Context, o Operation) (*Operation, bool, error) {
	r, created, err := l.MemoryLedger.Claim(ctx, o)
	if err == nil && l.lost.CompareAndSwap(false, true) {
		return nil, false, errors.New("commit acknowledgement lost")
	}
	return r, created, err
}

func (l *lostClaimAckLedger) Lookup(ctx context.Context, hash string) (*Operation, error) {
	if l.hideLookup {
		return nil, errors.New("connection temporarily unavailable")
	}
	return l.MemoryLedger.Lookup(ctx, hash)
}

// Both immediate confirmation and later reconciliation dispatch exactly once.
func TestLostClaimAcknowledgementDoesNotStrandQueuedReceipt(t *testing.T) {
	for _, hidden := range []bool{false, true} {
		ledger := &lostClaimAckLedger{MemoryLedger: NewMemoryLedger(), hideLookup: hidden}
		service := NewEphemeral(Config{Ledger: ledger})
		defer func() { _ = service.Close(context.Background()) }()
		var effects atomic.Int32
		run := func(context.Context) (string, error) { effects.Add(1); return "resource", nil }
		_, err := service.Submit(context.Background(), "lost-ack", "fixture", nil, run)
		if !hidden && err != nil {
			t.Fatal(err)
		}
		if hidden && err == nil {
			t.Fatal("unknown acceptance was reported as certain")
		}
		// The hidden lookup case must recover without any further client requests.
		if !hidden {
			var wg sync.WaitGroup
			for range 12 {
				wg.Go(func() { _, _ = service.Submit(context.Background(), "lost-ack", "fixture", nil, run) })
			}
			wg.Wait()
		}
		spec, _ := newOperation("lost-ack", "fixture", nil)
		deadline := time.Now().Add(3 * time.Second)
		var receipt *Operation
		for {
			found, _ := ledger.MemoryLedger.Lookup(context.Background(), spec.KeyHash)
			if found != nil && found.Status == "COMPLETED" {
				receipt = found
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("receipt remained queued", found)
			}
			time.Sleep(5 * time.Millisecond)
		}
		if receipt.ResourceID != "resource" || effects.Load() != 1 {
			t.Fatal(receipt, effects.Load())
		}
	}
}

type unavailableTerminalLedger struct {
	*MemoryLedger
	available atomic.Bool
	attempted chan struct{}
	once      sync.Once
}

func (l *unavailableTerminalLedger) Update(ctx context.Context, o Operation) error {
	if o.State().Terminal() && !l.available.Load() {
		l.once.Do(func() { close(l.attempted) })
		return errors.New("terminal receipt store unavailable")
	}
	return l.MemoryLedger.Update(ctx, o)
}

// Prolonged result-write failure is reconciled while the process remains alive.
func TestTerminalReceiptReconciliationNeverRepeatsEffect(t *testing.T) {
	ledger := &unavailableTerminalLedger{MemoryLedger: NewMemoryLedger(), attempted: make(chan struct{})}
	service := NewEphemeral(Config{Ledger: ledger})
	defer func() { _ = service.Close(context.Background()) }()
	var effects atomic.Int32
	receipt, err := service.Submit(context.Background(), "terminal-retry", "fixture", nil, func(context.Context) (string, error) { effects.Add(1); return "known-resource", nil })
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-ledger.attempted:
	case <-time.After(time.Second):
		t.Fatal("missing terminal persistence attempt")
	}
	ledger.available.Store(true)
	deadline := time.Now().Add(3 * time.Second)
	for {
		current, err := service.Operation(context.Background(), receipt.ID)
		if err != nil {
			t.Fatal(err)
		}
		if current.Status == "COMPLETED" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("terminal result was abandoned", current)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if effects.Load() != 1 {
		t.Fatal("effect was repeated", effects.Load())
	}
}
