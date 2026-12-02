package engine

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"ffuuzz/internal/corpus"
	"ffuuzz/internal/model"
	"github.com/rs/zerolog"
)

func TestCampaignWaitsForQueuedArtifactAndReportsLateFailure(t *testing.T) {
	for _, fail := range []bool{false, true} {
		name := "success"
		if fail {
			name = "failure"
		}
		t.Run(name, func(t *testing.T) {
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }))
			defer target.Close()
			c := model.Campaign{ID: name, Status: model.CampaignCreated, RecordingIDs: []string{"seed"}, Config: model.CampaignConfig{Target: model.TargetURL{BaseURL: target.URL}, Limits: model.CampaignLimits{Workers: 1, MaxTests: 1, ReqTimeoutMs: 1000}, Anomaly: model.AnomalyConfig{Detect5xx: true}}}
			cs := &resourceCampaignStore{items: map[string]model.Campaign{c.ID: c}}
			entered, release := make(chan struct{}), make(chan struct{})
			var releaseOnce sync.Once
			unblock := func() { releaseOnce.Do(func() { close(release) }) }
			t.Cleanup(unblock)
			pubCfg := model.DefaultArtifactPipelineConfig()
			pubCfg.Enabled = true
			e := NewEngine(cs, &mockFindingStore{}, &mockArtifactStore{}, corpus.NewManager(resourceRecordings{}, zerolog.Nop()), t.TempDir(), zerolog.Nop(), WithArtifactWriter(func(context.Context, string, []byte) error {
				close(entered)
				<-release
				if fail {
					return model.ErrStorageLimit
				}
				return nil
			}), WithArtifactPipeline(pubCfg))
			if err := e.StartCampaign(context.Background(), &c); err != nil {
				t.Fatal(err)
			}
			select {
			case <-entered:
			case <-time.After(2 * time.Second):
				t.Fatal("publisher not reached")
			}
			if !e.IsRunning(c.ID) {
				t.Fatal("campaign finished before publication")
			}
			e.mu.Lock()
			tracker := e.running[c.ID].execution
			e.mu.Unlock()
			if s := tracker.snapshot().Artifacts; s.Accepted != 1 || s.Pending != 1 || s.Published != 0 {
				t.Fatal(s)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
			defer cancel()
			if err := e.StopAll(ctx); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatal("shutdown did not wait", err)
			}
			unblock()
			drain, done := context.WithTimeout(context.Background(), 2*time.Second)
			defer done()
			if err := e.StopAll(drain); err != nil {
				t.Fatal(err)
			}
			stored, _ := cs.GetByID(drain, c.ID)
			want := model.CampaignStopped
			if fail {
				want = model.CampaignFailed
			}
			if stored.Status != want || e.IsRunning(c.ID) || e.resources.workers != 0 {
				t.Fatal("incorrect final lifecycle", stored.Status)
			}
			s := tracker.snapshot().Artifacts
			if !s.Closed || s.Pending != 0 || s.PendingBytes != 0 || tracker.artifactSnapshot != nil {
				t.Fatal("publication retained after shutdown", s)
			}
			if (!fail && s.Published != 1) || (fail && s.Failed != 1) {
				t.Fatal(s)
			}
		})
	}
}
