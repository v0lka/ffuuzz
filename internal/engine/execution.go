package engine

import (
	"context"
	"sync"
	"time"

	"ffuuzz/internal/corpus"
	"ffuuzz/internal/model"
	"ffuuzz/internal/mutate"
	"ffuuzz/internal/replayer"
	"github.com/rs/zerolog"
)

// ExecutionStatsStore persists bounded measured snapshots independently of pacing.
type ExecutionStatsStore interface {
	UpdateExecutionStats(context.Context, string, model.ExecutionStats) error
}

type executionTracker struct {
	visualization    *visualizationTracker
	mu               sync.Mutex
	stats            model.ExecutionStats
	rateSnapshot     func() model.AdaptiveRateStats // immutable, set before publication
	corpusSnapshot   func() model.CorpusStats       // installed under mu before worker startup
	artifactSnapshot func() model.ArtifactPipelineStats
	stateSnapshot    func() model.StateExplorationStats
	trendSnapshot    func() model.ControlTrends
	mlSnapshot       func() model.MLExecutionStats
}

func (t *executionTracker) snapshot() model.ExecutionStats {
	t.mu.Lock()
	defer t.mu.Unlock()
	s := t.stats
	if t.mlSnapshot != nil {
		ml := t.mlSnapshot()
		s.ML = &ml
	}
	if t.trendSnapshot != nil {
		trends := t.trendSnapshot()
		s.Trends = &trends
	}
	// Deep snapshots keep concurrent persistence independent of worker updates.
	if t.visualization != nil {
		s.Visualization = t.visualization.snapshot()
	}
	if t.rateSnapshot != nil {
		s.AdaptiveRate = t.rateSnapshot()
	}
	if t.corpusSnapshot != nil {
		s.Corpus = t.corpusSnapshot()
	}
	if t.artifactSnapshot != nil {
		s.Artifacts = t.artifactSnapshot()
	}
	if t.stateSnapshot != nil {
		s.StateExploration = t.stateSnapshot()
	}
	return s
}

// Freeze aggregate counters without retaining a finished campaign's graph in the registry.
func (t *executionTracker) setStateExploration(snapshot func() model.StateExplorationStats) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.stateSnapshot = snapshot
}

func (t *executionTracker) freezeStateExploration() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.stateSnapshot != nil {
		t.stats.StateExploration = t.stateSnapshot()
		t.stateSnapshot = nil
	}
}

func (t *executionTracker) setArtifactPipeline(p *artifactPipeline) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.artifactSnapshot = p.Stats
}
func (t *executionTracker) freezeArtifactPipeline() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.artifactSnapshot != nil {
		t.stats.Artifacts = t.artifactSnapshot()
		t.artifactSnapshot = nil
	}
}

func (t *executionTracker) setCorpusSource(source corpus.Source) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.corpusSnapshot = source.Stats
}

// Keep final counters without retaining the closed source/index in the idle
// traffic registry. No payload or file descriptor belongs to saved statistics.
func (t *executionTracker) freezeCorpusSource() {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.corpusSnapshot != nil {
		t.stats.Corpus = t.corpusSnapshot()
		t.corpusSnapshot = nil
	}
}

func (t *executionTracker) request(e replayer.RequestEvent) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if e.Started {
		t.stats.RequestsAttempted++
	}
	if e.Sent {
		t.stats.RequestsSent++
	}
	if e.Response {
		t.stats.ResponsesReceived++
	}
	if e.Failed {
		t.stats.RequestErrors++
	}
	if e.Unsent {
		t.stats.RequestsUnsent++
	}
	if e.BodyError {
		t.stats.ResponseReadErrors++
	}
	if e.Rejected {
		t.stats.RequestsRejected++
	}
}

func (t *executionTracker) taskStarted() {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.stats.TasksAttempted++
	t.mu.Unlock()
}

func (t *executionTracker) taskGenerated() {
	t.mu.Lock()
	t.stats.TasksGenerated++
	t.mu.Unlock()
}

// Once all primary workers have stopped, any generated task that never
// started was skipped (including the task waiting to enter a full queue).
func (t *executionTracker) finishTasks() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.stats.TasksSkipped = t.stats.TasksGenerated - t.stats.TasksAttempted
	if t.stats.TasksSkipped < 0 {
		t.stats.TasksSkipped = 0
	}
}

func (t *executionTracker) taskFinished(failed bool) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if failed {
		t.stats.TasksFailed++
	} else {
		t.stats.TasksCompleted++
	}
}

func (t *executionTracker) mutation(status mutate.MutationStatus) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.stats.MutationAttempts++
	switch status {
	case mutate.MutationApplied:
		t.stats.MutationsApplied++
	case mutate.MutationGenerationError:
		t.stats.MutationErrors++
	default:
		t.stats.MutationsSkipped++ // skipped and no_op do not claim an applied mutation
	}
}

// Flush uses its own bounded context so stopping the campaign does not discard
// the final snapshot. Serial flushes cannot overwrite newer snapshots.
func persistExecutionStats(store ExecutionStatsStore, id string, tracker *executionTracker, logger zerolog.Logger) func() error {
	finish, _ := persistExecutionStatsWithFlush(store, id, tracker, logger)
	return finish
}

// Explicit flush requests are serialized with periodic and final writes.
func persistExecutionStatsWithFlush(store ExecutionStatsStore, id string, tracker *executionTracker, logger zerolog.Logger) (func() error, func() error) {
	if store == nil {
		return func() error { return nil }, func() error { return nil }
	}
	requests := make(chan chan error)
	stop := make(chan struct{})
	done := make(chan struct{})
	var finalErr error
	flush := func() error {
		tracker.sampleVisualization(time.Now())
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		err := store.UpdateExecutionStats(ctx, id, tracker.snapshot())
		if err != nil {
			logger.Warn().Err(err).Msg("persist execution stats failed")
		}
		return err
	}
	go func() {
		defer close(done)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case response := <-requests:
				response <- flush()
			case <-ticker.C:
				_ = flush()
			case <-stop:
				finalErr = flush()
				return
			}
		}
	}()
	var once sync.Once
	finish := func() error { once.Do(func() { close(stop); <-done }); return finalErr }
	request := func() error {
		response := make(chan error, 1)
		select {
		case requests <- response:
			return <-response
		case <-done:
			return finalErr
		}
	}
	return finish, request
}
