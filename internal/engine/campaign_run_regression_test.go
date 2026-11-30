package engine

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"ffuuzz/internal/corpus"
	"ffuuzz/internal/model"
	"github.com/rs/zerolog"
)

func TestStartCampaignWithoutRecordingsDoesNotCreateRun(t *testing.T) {
	campaign := model.Campaign{ID: "campaign", Status: model.CampaignCreated}
	store := &runHistoryFixture{mockCampaignStore: &mockCampaignStore{}, campaign: campaign}
	e := NewEngine(store, &mockFindingStore{}, &mockArtifactStore{}, corpus.NewManager(resourceRecordings{}, zerolog.Nop()), t.TempDir(), zerolog.Nop())
	err := e.StartCampaign(context.Background(), &campaign)
	if !errors.Is(err, model.ErrNoCampaignRecordings) || len(store.history) != 0 || store.campaign.Status != model.CampaignCreated {
		t.Fatalf("empty start: %v, history=%+v, campaign=%+v", err, store.history, store.campaign)
	}
}

type runHistoryFixture struct {
	*mockCampaignStore
	mu       sync.Mutex
	campaign model.Campaign
	history  []model.CampaignRun
}

func (s *runHistoryFixture) GetByID(context.Context, string) (*model.Campaign, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.campaign
	return &c, nil
}
func (s *runHistoryFixture) BeginRun(_ context.Context, c *model.Campaign, r model.CampaignRun) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.campaign = *c
	s.campaign.ActiveRunID = r.ID
	s.campaign.Status = model.CampaignStarting
	s.history = append(s.history, r)
	return nil
}
func (s *runHistoryFixture) PrepareRun(_ context.Context, id, digest string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.history {
		if s.history[i].ID == id {
			s.history[i].CorpusSHA256 = digest
		}
	}
	return nil
}
func (s *runHistoryFixture) CompleteRun(_ context.Context, id string, status model.CampaignStatus, stats model.ExecutionStats, reason string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.history {
		if s.history[i].ID == id {
			s.history[i].Status = status
			s.history[i].Execution = stats
			s.history[i].CompletionReason = reason
		}
	}
	s.campaign.Status = status
	s.campaign.Execution = stats
	return nil
}
func (s *runHistoryFixture) UpdateRunExecutionStats(context.Context, string, model.ExecutionStats) error {
	return nil
}

// Completion does not wait for a manual replay to release its shared pacing lease.
func TestCampaignRunHistoryAndFinalStatsWithOutstandingReplayLease(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) }))
	defer target.Close()
	c := model.Campaign{ID: "campaign", Status: model.CampaignCreated, RecordingIDs: []string{"seed"}, Config: model.CampaignConfig{Target: model.TargetURL{BaseURL: target.URL}, Limits: model.CampaignLimits{Workers: 1, MaxTests: 1, RPS: 10000, ReqTimeoutMs: 1000}}}
	store := &runHistoryFixture{mockCampaignStore: &mockCampaignStore{}, campaign: c}
	e := NewEngine(store, &mockFindingStore{}, &mockArtifactStore{}, corpus.NewManager(resourceRecordings{}, zerolog.Nop()), t.TempDir(), zerolog.Nop())
	_, release, err := e.traffic.forReproduce(context.Background(), c.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer checkTrafficRelease(t, release)
	for range 2 {
		current, _ := store.GetByID(context.Background(), c.ID)
		if err := e.StartCampaign(context.Background(), current); err != nil {
			t.Fatal(err)
		}
		e.campaignWG.Wait()
	}
	if len(store.history) != 2 || store.history[0].ID == store.history[1].ID {
		t.Fatal("history identities collapsed")
	}
	for _, r := range store.history {
		if r.Status != model.CampaignFinished || r.CompletionReason != string(model.RunTestLimit) || r.Execution.TasksCompleted != 1 || r.Execution.RequestsSent != 1 || r.CorpusSHA256 == "" || r.AlgorithmVersion == "" || r.ConfigVersion != 1 {
			t.Fatalf("run snapshot incomplete: %+v", r)
		}
	}
	if e.IsRunning(c.ID) {
		t.Fatal("shared manual lease prevented run completion")
	}
}

// Idle pacing retention never changes the primary run's counter semantics.
func TestRunStatisticsDoNotDependOnTrafficCacheEviction(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &executionCampaignStore{mockCampaignStore: &mockCampaignStore{}}
		e := NewEngine(store, &mockFindingStore{}, &mockArtifactStore{}, nil, t.TempDir(), zerolog.Nop())
		cfg := model.CampaignConfig{Limits: model.CampaignLimits{Workers: 1, MaxTests: 1, ReqTimeoutMs: 1000}}
		seeds := []model.RecordingSession{{Entries: []model.Exchange{{Request: model.RequestData{Method: "GET", BodyTruncated: true}}}}}
		for _, idle := range []time.Duration{0, 0, 2 * time.Second} {
			time.Sleep(idle)
			e.runCampaign(context.Background(), "same", cfg, seeds, nil, nil)
			if store.snapshot.TasksAttempted != 1 {
				t.Fatal("run counters depend on idle cache", store.snapshot.TasksAttempted)
			}
		}
	})
}
