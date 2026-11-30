package engine

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/rs/zerolog"
)

type capacityArtifactStore struct{ offline *atomic.Bool }

func (s capacityArtifactStore) SetPublication(context.Context, model.Artifact) error {
	if s.offline.Load() {
		return errors.New("injected temporary storage outage")
	}
	return nil
}

type capacityCampaignStore struct {
	CampaignStore
	offline *atomic.Bool
	writes  atomic.Int32
}

func (s *capacityCampaignStore) CompleteRun(context.Context, string, model.CampaignStatus, model.ExecutionStats, string) error {
	if s.offline.Load() {
		return errors.New("injected temporary storage outage")
	}
	s.writes.Add(1)
	return nil
}

// Exercise real publication admission and draining, with a smaller control case.
func TestCampaignCompletionSurvivesArtifactQueueSaturation(t *testing.T) {
	for _, count := range []int{255, 256} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			cfg := model.ArtifactPipelineConfig{Enabled: true, Files: 256, Bytes: 16 << 20}
			if err := cfg.Validate(); err != nil {
				t.Fatal(err)
			}
			var offline atomic.Bool
			offline.Store(true)
			q := newCompletionQueue()
			gate, entered := make(chan struct{}), make(chan struct{})
			var first sync.Once
			publisher := &artifactPublisher{campaignID: "review", artifacts: capacityArtifactStore{&offline}, completions: q, logger: zerolog.Nop(),
				artifactWriter: func(context.Context, string, []byte) error {
					first.Do(func() { close(entered); <-gate })
					return nil
				}}
			work, cancelWork := context.WithCancel(context.Background())
			defer cancelWork()
			p := newArtifactPipeline(cfg, publisher.publishArtifact, func(error) { cancelWork() }, nil)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			for i := 0; i < count; i++ {
				if err := p.Submit(ctx, fmt.Sprintf("finding-%d", i), []byte(`{"evidence":true}`)); err != nil {
					t.Fatal(err)
				}
			}
			<-entered
			close(gate)
			p.CloseAndWait()
			if work.Err() == nil || len(q.pending) != count {
				t.Fatal("accepted publication did not drain as expected", len(q.pending))
			}
			store := &capacityCampaignStore{offline: &offline}
			released := false
			active := &campaignRuntime{run: &model.CampaignRun{ID: "review-run"}, cancel: func(error) {}, release: func() { released = true }}
			e := &Engine{campaigns: store, completions: q, running: map[string]*campaignRuntime{"review": active}}
			if err := e.completeCampaign(ctx, "review", active, model.CampaignFailed); err == nil {
				t.Fatal("outage should be visible")
			}
			e.releaseReservation(active)
			offline.Store(false)
			if err := q.Flush(ctx); err != nil {
				t.Fatal(err)
			}
			if !released || e.IsRunning("review") || store.writes.Load() != 1 {
				t.Fatal("terminal state was lost after artifact saturation", released, store.writes.Load(), len(q.pending))
			}
			if len(q.pending) != 0 || q.ordinary != 0 {
				t.Fatal("completion capacity leaked")
			}

		})
	}
}
