package engine

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"ffuuzz/internal/corpus"
	"ffuuzz/internal/model"
	"ffuuzz/internal/traffic"
	"github.com/rs/zerolog"
)

func TestCampaignKeepsTaskGuardAndCancellationAfterStartReturns(t *testing.T) {
	entered := make(chan struct{})
	var once sync.Once
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(entered) })
		<-r.Context().Done()
	}))
	defer target.Close()
	c := model.Campaign{ID: "campaign", Status: model.CampaignCreated, RecordingIDs: []string{"seed"}, Config: model.CampaignConfig{
		Target: model.TargetURL{BaseURL: target.URL}, Limits: model.CampaignLimits{Workers: 1, MaxTests: 1, RPS: 10000, ReqTimeoutMs: 5000},
	}}
	store := &runHistoryFixture{mockCampaignStore: &mockCampaignStore{}, campaign: c}
	e := NewEngine(store, &mockFindingStore{}, &mockArtifactStore{}, corpus.NewManager(resourceRecordings{}, zerolog.Nop()), t.TempDir(), zerolog.Nop())
	defer func() { _ = e.StopAll(context.Background()) }()
	task, stopTask := context.WithCancel(context.Background())
	defer stopTask()
	observed := make(chan *http.Request, 1)
	ctx := traffic.WithHTTPGuard(context.Background(), &traffic.HTTPGuard{Context: task, Lane: traffic.New(1, 1000), Check: func(_ context.Context, req *http.Request) error {
		select {
		case observed <- req:
		default:
		}
		return nil
	}})
	if err := e.StartCampaign(ctx, &c); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("run did not enter HTTP fixture")
	}
	select {
	case <-observed:
	default:
		t.Fatal("detached engine lost guard")
	}
	stopTask()
	done := make(chan struct{})
	go func() { e.campaignWG.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("task Stop did not cancel detached engine run")
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if len(store.history) != 1 || store.history[0].Status != model.CampaignStopped {
		t.Fatal("cancelled task run not terminal", store.history)
	}
}
