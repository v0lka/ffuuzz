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
	"github.com/rs/zerolog"
)

// Both lifecycle entry points cancel replay before persisting their distinct cause.
func TestHTTPRunPersistsUserStopAndRuntimeShutdown(t *testing.T) {
	for _, shutdown := range []bool{false, true} {
		t.Run(map[bool]string{false: "stop", true: "shutdown"}[shutdown], func(t *testing.T) {
			entered := make(chan struct{})
			var once sync.Once
			target := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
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
			if err := e.StartCampaign(context.Background(), &c); err != nil {
				t.Fatal(err)
			}
			select {
			case <-entered:
			case <-time.After(3 * time.Second):
				t.Fatal("HTTP run did not issue its request")
			}
			var err error
			want := model.RunUserStopped
			if shutdown {
				want = model.RunRuntimeShutdown
				err = e.StopAll(context.Background())
			} else {
				err = e.StopCampaign(context.Background(), c.ID)
				e.campaignWG.Wait()
			}
			if err != nil {
				t.Fatal(err)
			}
			store.mu.Lock()
			defer store.mu.Unlock()
			if len(store.history) != 1 || store.history[0].Status != model.CampaignStopped || store.history[0].CompletionReason != string(want) {
				t.Fatal("HTTP terminal cause lost", store.history)
			}
		})
	}
}
