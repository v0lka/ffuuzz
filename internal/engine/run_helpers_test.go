package engine

import (
	"context"

	"ffuuzz/internal/anomaly"
	"ffuuzz/internal/corpus"
	"ffuuzz/internal/model"
)

// Fixtures reuse production execution through a small in-memory corpus adapter.
func (e *Engine) runCampaign(
	ctx context.Context,
	campaignID string,
	cfg model.CampaignConfig,
	seeds []model.RecordingSession,
	baselines map[string]*anomaly.BaselineEntry,
	planner *EndpointPlanner,
) {
	pipeline := newCampaignPipeline(cfg.Mutations)
	if dict := pipeline.Dict(); dict != nil {
		dict.ExtractFromTraffic(seeds)
	}
	e.runCampaignSource(ctx, campaignID, &preparedRun{config: cfg, source: corpus.MemorySource{Sessions: seeds}, pipeline: pipeline, recordedStatuses: corpus.RecordedStatuses(seeds), planner: planner})
}

// Run processes tasks from taskCh until ctx is cancelled or taskCh is closed.
func (w *Worker) Run(ctx context.Context, taskCh <-chan SeedTask) {
	for {
		select {
		case <-ctx.Done():
			return
		case task, ok := <-taskCh:
			if !ok {
				return
			}
			w.processTask(ctx, task)
		}
	}
}
