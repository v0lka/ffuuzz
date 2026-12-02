package engine

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/rs/zerolog"
)

// Model the store's immutable terminal comparison after a lost commit reply.
type terminalOutcomeStore struct {
	mockCampaignStore
	committed   []byte
	calls       int
	afterCommit func()
	unavailable bool
}

func (s *terminalOutcomeStore) CompleteRun(_ context.Context, _ string, _ model.CampaignStatus, stats model.ExecutionStats, _ string) error {
	data, err := json.Marshal(stats)
	if err != nil {
		return err
	}
	s.calls++
	if s.committed == nil {
		s.committed = append([]byte(nil), data...)
		if s.afterCommit != nil {
			s.afterCommit()
		}
		return errors.New("commit acknowledgement lost")
	}
	if string(s.committed) != string(data) {
		return errors.New("run already completed differently")
	}
	if s.unavailable {
		return errors.New("receipt storage unavailable")
	}
	return nil
}

func terminalOutcomeEngine(t *testing.T, store *terminalOutcomeStore, tracker *executionTracker) (*Engine, *campaignRuntime, *int) {
	t.Helper()
	e := NewEngine(store, &mockFindingStore{}, &mockArtifactStore{}, nil, t.TempDir(), zerolog.Nop())
	released := new(int)
	active := &campaignRuntime{run: &model.CampaignRun{ID: "run"}, execution: tracker,
		cancel: func(error) {}, release: func() { *released++ }}
	e.running["campaign"] = active
	return e, active, released
}

// Expiration changes the live pacing view without changing the saved run outcome.
func TestTerminalOutcomeSurvivesRetryAfterExpiry(t *testing.T) {
	limiter := NewLimiter(100)
	defer limiter.Close()
	rate := newAdaptiveRate(limiter, 100, model.AdaptiveRateStats{})
	store := &terminalOutcomeStore{}
	e, active, released := terminalOutcomeEngine(t, store, &executionTracker{rateSnapshot: rate.snapshot})
	until := time.Now().Add(200 * time.Millisecond)
	rate.stats.PauseUntil = until.UTC().Format(time.RFC3339Nano)
	store.afterCommit = func() {
		var saved model.ExecutionStats
		if err := json.Unmarshal(store.committed, &saved); err != nil || saved.AdaptiveRate.PauseUntil == "" {
			t.Fatal("fixture must commit an active pause", err)
		}
		time.Sleep(max(0, time.Until(until)) + time.Millisecond)
	}
	if err := e.completeCampaign(context.Background(), "campaign", active, model.CampaignFinished); err != nil {
		t.Fatal(err)
	}
	if store.calls != 2 || e.IsRunning("campaign") || *released != 1 || rate.snapshot().PauseUntil != "" {
		t.Fatal("completion failed to release ownership after expiry", store.calls, *released)
	}
}

// Reconciliation keeps its first snapshot while manual reproduction remains live.
func TestTerminalOutcomeSurvivesLaterSharedTraffic(t *testing.T) {
	limiter := NewLimiter(100)
	defer limiter.Close()
	rate := newAdaptiveRate(limiter, 100, model.AdaptiveRateStats{})
	tracker := &executionTracker{rateSnapshot: rate.snapshot}
	store := &terminalOutcomeStore{unavailable: true}
	e, active, released := terminalOutcomeEngine(t, store, tracker)
	if err := e.completeCampaign(context.Background(), "campaign", active, model.CampaignFinished); err == nil {
		t.Fatal("storage outage hidden")
	}
	if !e.IsRunning("campaign") || *released != 0 {
		t.Fatal("unacknowledged receipt lost its owner")
	}
	rate.mu.Lock()
	rate.stats.ControlSamples++
	rate.mu.Unlock()
	store.unavailable = false
	if err := e.completions.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if e.IsRunning("campaign") || *released != 1 || tracker.snapshot().AdaptiveRate.ControlSamples != 1 {
		t.Fatal("completion changed or froze shared pacing", *released)
	}
}
