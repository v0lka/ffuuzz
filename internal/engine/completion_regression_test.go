package engine

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/rs/zerolog"
)

// Transient storage failure retains ownership; reconciliation repeats no target work.
func TestTerminalReceiptRetainsOwnerUntilAcknowledged(t *testing.T) {
	var writes atomic.Int32
	var released atomic.Int32
	store := &mockCampaignStore{updateStatusFn: func(context.Context, string, model.CampaignStatus, model.CampaignStatus) (bool, error) {
		if writes.Add(1) <= 3 {
			return false, errors.New("temporary database failure")
		}
		return true, nil
	}}
	engine := NewEngine(store, &mockFindingStore{}, &mockArtifactStore{}, nil, t.TempDir(), zerolog.Nop())
	active := &campaignRuntime{cancel: func(error) {}, release: func() { released.Add(1) }}
	engine.running["campaign"] = active
	if err := engine.completeCampaign(context.Background(), "campaign", active, model.CampaignFinished, model.CampaignRunning); err == nil {
		t.Fatal("failure hidden")
	}
	engine.releaseReservation(active)
	if !engine.IsRunning("campaign") || released.Load() != 0 {
		t.Fatal("unacknowledged completion lost its owner")
	}
	if err := engine.completions.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if engine.IsRunning("campaign") || released.Load() != 1 || writes.Load() != 4 {
		t.Fatal("completion did not settle exactly once", released.Load(), writes.Load())
	}
}

// One slow completion cannot hold unrelated admission or another completion's I/O.
func TestCompletionRetriesArePerIdentityAndCancelable(t *testing.T) {
	q := newCompletionQueue()
	entered, unblock := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- q.Try(context.Background(), "slow", func(context.Context) error { close(entered); <-unblock; return nil }, nil)
	}()
	<-entered
	quick := make(chan error, 1)
	go func() { quick <- q.Try(context.Background(), "fast", func(context.Context) error { return nil }, nil) }()
	select {
	case err := <-quick:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		close(unblock)
		t.Fatal("unrelated completion blocked")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := q.Try(ctx, "slow", nil, nil); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	close(unblock)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// A stale callback releases only its own runtime token.
func TestTerminalReceiptCannotDeleteNewRuntimeToken(t *testing.T) {
	var fail atomic.Bool
	fail.Store(true)
	store := &mockCampaignStore{updateStatusFn: func(context.Context, string, model.CampaignStatus, model.CampaignStatus) (bool, error) {
		if fail.Load() {
			return false, errors.New("offline")
		}
		return true, nil
	}}
	e := NewEngine(store, &mockFindingStore{}, &mockArtifactStore{}, nil, t.TempDir(), zerolog.Nop())
	old := &campaignRuntime{cancel: func(error) {}}
	e.running["same"] = old
	_ = e.completeCampaign(context.Background(), "same", old, model.CampaignFinished, model.CampaignRunning)
	next := &campaignRuntime{cancel: func(error) {}}
	e.running["same"] = next
	fail.Store(false)
	if err := e.completions.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if e.running["same"] != next {
		t.Fatal("old completion removed a newer runtime")
	}
}

// Finalization cannot release a run while its uncertain metadata may still arrive.
func TestPendingFindingMetadataRetainsCampaignIdentity(t *testing.T) {
	writes, releases := 0, 0
	store := &mockCampaignStore{updateStatusFn: func(context.Context, string, model.CampaignStatus, model.CampaignStatus) (bool, error) {
		writes++
		return true, nil
	}}
	e := NewEngine(store, &mockFindingStore{}, &mockArtifactStore{}, nil, t.TempDir(), zerolog.Nop())
	active := &campaignRuntime{cancel: func(error) {}, release: func() { releases++ }}
	e.running["campaign"] = active
	q := e.completions
	if err := q.reserve(context.Background(), "finding:pending", 1024, "artifact:pending", "campaign"); err != nil {
		t.Fatal(err)
	}
	offline := true
	if err := q.Try(context.Background(), "finding:pending", func(context.Context) error {
		if offline {
			return errors.New("metadata acknowledgement unavailable")
		}
		return nil
	}, func() { q.ReleaseReservation("artifact:pending") }); err == nil {
		t.Fatal("outage hidden")
	}
	if err := e.completeCampaign(context.Background(), "campaign", active, model.CampaignFailed, model.CampaignRunning); err == nil {
		t.Fatal("run finalized before its finding")
	}
	if writes != 0 || releases != 0 || !e.IsRunning("campaign") {
		t.Fatal(writes, releases)
	}
	offline = false
	// Owned completion runs first and deliberately waits; the following pass settles it.
	_ = q.Flush(context.Background())
	if err := q.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if writes != 1 || releases != 1 || e.IsRunning("campaign") || q.bytes != 0 || q.ordinary != 0 {
		t.Fatal(writes, releases, q.bytes, q.ordinary)
	}
}
