package engine

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/rs/zerolog"
)

type registryStore struct {
	*mockCampaignStore
	get   func(context.Context, string) (*model.Campaign, error)
	write func(context.Context, string, model.ExecutionStats) error
}

func (s registryStore) GetByID(ctx context.Context, id string) (*model.Campaign, error) {
	return s.get(ctx, id)
}
func (s registryStore) UpdateExecutionStats(ctx context.Context, id string, stats model.ExecutionStats) error {
	if s.write != nil {
		return s.write(ctx, id, stats)
	}
	return nil
}

func registryCampaign(id string) *model.Campaign {
	return &model.Campaign{ID: id, Config: model.CampaignConfig{Limits: model.CampaignLimits{RPS: 100}}}
}

// A blocked initialization cannot consume another campaign's cancellation budget.
func TestRegistryLookupDoesNotBlockOtherCampaigns(t *testing.T) {
	entered, unblock := make(chan struct{}), make(chan struct{})
	stop := sync.OnceFunc(func() { close(unblock) })
	defer stop()
	store := registryStore{mockCampaignStore: &mockCampaignStore{}, get: func(ctx context.Context, id string) (*model.Campaign, error) {
		if id == "slow" {
			close(entered)
			select {
			case <-unblock:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return registryCampaign(id), nil
	}}
	registry := newCampaignTrafficRegistry(store, zerolog.Nop())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, release, err := registry.forReproduce(context.Background(), "slow")
		if err == nil {
			checkTrafficRelease(t, release)
		}
	}()
	<-entered
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, release, err := registry.forReproduce(ctx, "independent")
	if err != nil {
		t.Fatal("independent lookup blocked by SQL", err)
	}
	checkTrafficRelease(t, release)
	// Same-campaign waiters can leave without canceling the original lookup.
	wait, stopWait := context.WithTimeout(context.Background(), 15*time.Millisecond)
	defer stopWait()
	if _, _, err := registry.forReproduce(wait, "slow"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("pending lookup ignored cancellation", err)
	}
	stop()
	<-done
}

// Final persistence fences only the campaign being retired.
func TestRegistryFinalFlushIsPerCampaign(t *testing.T) {
	entered, unblock := make(chan struct{}), make(chan struct{})
	stop := sync.OnceFunc(func() { close(unblock) })
	defer stop()
	var signal sync.Once
	store := registryStore{mockCampaignStore: &mockCampaignStore{}, get: func(_ context.Context, id string) (*model.Campaign, error) { return registryCampaign(id), nil },
		write: func(ctx context.Context, id string, _ model.ExecutionStats) error {
			if id == "slow" {
				signal.Do(func() { close(entered) })
				select {
				case <-unblock:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			return nil
		}}
	registry := newCampaignTrafficRegistry(store, zerolog.Nop())
	_, release := registry.forCampaign("slow", 100)
	finished := make(chan struct{})
	go func() { checkTrafficRelease(t, release); close(finished) }()
	<-entered
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, releaseOther, err := registry.forReproduce(ctx, "other")
	if err != nil {
		t.Fatal("another campaign was blocked by final persistence", err)
	}
	checkTrafficRelease(t, releaseOther)
	wait, cancelWait := context.WithTimeout(ctx, 15*time.Millisecond)
	defer cancelWait()
	if _, _, err := registry.forReproduce(wait, "slow"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("same-campaign observer bypassed final flush", err)
	}
	stop()
	<-finished
	_, releaseAgain, err := registry.forReproduce(ctx, "slow")
	if err != nil {
		t.Fatal(err)
	}
	checkTrafficRelease(t, releaseAgain)
}

// Concurrent first observers share one restored snapshot and one pacing object.
func TestRegistryCoalescesInitialLookup(t *testing.T) {
	var reads atomic.Int32
	store := registryStore{mockCampaignStore: &mockCampaignStore{}, get: func(_ context.Context, id string) (*model.Campaign, error) {
		reads.Add(1)
		return registryCampaign(id), nil
	}}
	registry := newCampaignTrafficRegistry(store, zerolog.Nop())
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			_, release, err := registry.forReproduce(context.Background(), "campaign")
			if err != nil {
				t.Error(err)
				return
			}
			checkTrafficRelease(t, release)
		})
	}
	wg.Wait()
	if reads.Load() != 1 {
		t.Fatal("duplicate initialization", reads.Load())
	}
}
