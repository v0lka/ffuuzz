package engine

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"

	"ffuuzz/internal/corpus"
	"ffuuzz/internal/model"
)

// A run owns producers and consumers; it cannot transition campaign state itself.
type campaignExecution struct {
	ctx            context.Context
	cancel         context.CancelFunc
	cancelDeadline context.CancelFunc
	failed         atomic.Bool
	source         corpus.Source
	worker         WorkerConfig
	workers        int
	queue          *taskQueue
	scheduler      runScheduler
	execution      *executionTracker
	publication    *artifactPipeline
	findingBatch   *findingBatcher
	finishStats    func() error
	releaseTraffic func() error
}

func (r *campaignExecution) fail(error) { r.failed.Store(true); r.cancel() }

func (r *campaignExecution) execute() int {
	var workers sync.WaitGroup
	for i := 0; i < r.workers; i++ {
		config := r.worker
		config.ID = i
		worker := NewWorker(config)
		workers.Add(1)
		go func() { defer workers.Done(); worker.runQueue(r.ctx, r.queue) }()
	}
	generated := r.scheduler.generate(r.ctx, r.queue, r.workers)
	workers.Wait()
	// Accepted findings drain before files, then the final statistics snapshot.
	r.drain()
	return generated
}

func (r *campaignExecution) drain() {
	// All accepted inserts are acknowledged before terminal campaign status.
	if r.findingBatch != nil {
		r.findingBatch.CloseAndWait()
	}
	if err := r.source.Close(); err != nil {
		r.failed.Store(true)
		r.scheduler.logger.Error().Msg("corpus snapshot close failed")
	}
	r.execution.freezeCorpusSource()
	if r.publication != nil {
		r.publication.CloseAndWait()
		r.execution.freezeArtifactPipeline()
	}
	r.execution.finishTasks()
	r.execution.freezeStateExploration()
	// Pending metadata keeps visualization alive until terminal acknowledgement.
	if err := r.finishStats(); err != nil {
		if r.worker.RunID == "" {
			r.failed.Store(true)
		}
		r.scheduler.logger.Warn().Err(err).Msg("final snapshot will be retried with terminal run state")
	}
}

func (r *campaignExecution) outcome(parent context.Context, generated int) (model.CampaignStatus, string) {
	// Determine final status
	finalStatus := model.CampaignFinished
	if parent.Err() != nil {
		finalStatus = model.CampaignStopped
	}
	if r.failed.Load() {
		finalStatus = model.CampaignFailed
	}
	reason := string(model.RunCompleted)
	if r.scheduler.limits.MaxTests > 0 && generated >= r.scheduler.limits.MaxTests {
		reason = string(model.RunTestLimit)
	}
	if errors.Is(r.ctx.Err(), context.DeadlineExceeded) {
		reason = string(model.RunDurationLimit)
	}
	if finalStatus == model.CampaignStopped {
		reason = string(model.RunInterruptionReason(parent))
	}
	if finalStatus == model.CampaignFailed {
		reason = string(model.RunExecutionFailed)
	}

	return finalStatus, reason
}

// Cleanup also runs after final persistence and grouping, retaining their traffic scope.
func (r *campaignExecution) close() {
	r.cancelDeadline()
	r.cancel()
	if r.findingBatch != nil {
		r.findingBatch.CloseAndWait()
	}
	_ = r.finishStats()
	r.execution.freezeStateExploration()
	r.execution.freezeML()
	_ = r.releaseTraffic()
}
