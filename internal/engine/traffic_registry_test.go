package engine

import (
	"context"
	"errors"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/replayer"
	"github.com/rs/zerolog"
)

func TestTrafficRegistrySharesLiveCampaignAndRestoresFinishedCounters(t *testing.T) {
	store := &executionCampaignStore{mockCampaignStore: &mockCampaignStore{}, config: model.CampaignConfig{Limits: model.CampaignLimits{RPS: 10}}}
	registry := newCampaignTrafficRegistry(store, zerolog.Nop())
	traffic, releaseCampaign := registry.forCampaign("campaign", 10)
	policy, releaseJob, err := registry.forReproduce(context.Background(), "campaign")
	if err != nil {
		t.Fatal(err)
	}
	if policy != traffic.policy {
		t.Fatal("concurrent reproduction received an independent limit")
	}
	policy.Observe(replayer.RequestEvent{Started: true, Sent: true, Response: true})
	// Statistical warmup is shared and persisted independently of adaptive pacing.
	for range 12 {
		policy.ControlObserved("scope", replayer.ExchangeResult{RequestSent: true, StatusCode: 200, DurationMs: 100})
	}
	checkTrafficRelease(t, releaseCampaign)
	policy.Observe(replayer.RequestEvent{Started: true, Sent: true, Response: true})
	checkTrafficRelease(t, releaseJob)
	if store.trafficSnapshot.RequestsSent != 2 {
		t.Fatalf("lost concurrent counters: %+v", store.trafficSnapshot)
	}
	if store.trafficSnapshot.Trends == nil || store.trafficSnapshot.Trends.Observations != 12 || len(store.trafficSnapshot.Trends.Scopes) != 1 || store.trafficSnapshot.Trends.Scopes[0].Phase != "monitoring" {
		t.Fatal("control trend snapshot lost")
	}
	// A fresh registry models a process restart; no in-memory counters survive.
	restarted := newCampaignTrafficRegistry(store, zerolog.Nop())
	policy, releaseJob, err = restarted.forReproduce(context.Background(), "campaign")
	if err != nil {
		t.Fatal(err)
	}
	defer checkTrafficRelease(t, releaseJob)
	if err := policy.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Millisecond)
	defer cancel()
	if err := policy.Wait(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("persisted rate was ignored: %v", err)
	}
	policy.Observe(replayer.RequestEvent{Started: true, Sent: true, Response: true})
	checkTrafficRelease(t, releaseJob)
	if store.trafficSnapshot.RequestsSent != 3 || store.trafficSnapshot.RequestsAttempted != 3 {
		t.Fatalf("restart reset counters: %+v", store.trafficSnapshot)
	}
	if store.trafficSnapshot.Trends.Epoch != 2 || store.trafficSnapshot.Trends.Observations != 12 || len(store.trafficSnapshot.Trends.Scopes) != 0 {
		t.Fatal("restart reused stale trend baseline")
	}
}

func TestAdjacentReplayJobsDoNotResetRatePermits(t *testing.T) {
	store := &executionCampaignStore{mockCampaignStore: &mockCampaignStore{}, config: model.CampaignConfig{Limits: model.CampaignLimits{RPS: 10}}}
	registry := newCampaignTrafficRegistry(store, zerolog.Nop())
	policy, release, err := registry.forReproduce(context.Background(), "campaign")
	if err != nil {
		t.Fatal(err)
	}
	if err := policy.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	checkTrafficRelease(t, release)
	policy, release, err = registry.forReproduce(context.Background(), "campaign")
	if err != nil {
		t.Fatal(err)
	}
	defer checkTrafficRelease(t, release)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Millisecond)
	defer cancel()
	if err := policy.Wait(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("new job reset the shared permit: %v", err)
	}
}

// Cleanup acknowledgements are part of the traffic-sharing contract.
func checkTrafficRelease(t testing.TB, release func() error) {
	t.Helper()
	if err := release(); err != nil {
		t.Error(err)
	}
}
