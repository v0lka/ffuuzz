package engine

import (
	"context"
	"errors"
	"sync"
	"time"

	"ffuuzz/internal/artifactio"
	"ffuuzz/internal/model"
)

var errArtifactPipelineClosed = errors.New("artifact pipeline closed")

type artifactJob struct {
	findingID string
	data      []byte // private, immutable JSON; never a borrowed corpus/session
	deadline  time.Time
}

// A campaign owns one publisher, with count AND byte admission limits including
// in-flight data. One consumer preserves rewrite order for the same finding.
// Close drains accepted evidence even after replay/producer cancellation.
type artifactPipeline struct {
	mu           sync.Mutex
	jobs         chan artifactJob
	changed      chan struct{}
	done         chan struct{}
	closed       bool
	stats        model.ArtifactPipelineStats
	publish      func(context.Context, string, []byte) error
	publishBatch func([]artifactJob) []error
	onError      func(error)
}

func newArtifactPipeline(cfg model.ArtifactPipelineConfig, publish func(context.Context, string, []byte) error, onError func(error), batch func([]artifactJob) []error) *artifactPipeline {
	p := &artifactPipeline{jobs: make(chan artifactJob, cfg.Files), changed: make(chan struct{}), done: make(chan struct{}), publish: publish, onError: onError,
		publishBatch: batch,
		stats:        model.ArtifactPipelineStats{Available: true, LimitFiles: cfg.Files, LimitBytes: cfg.Bytes}}
	go p.run()
	return p
}

func (p *artifactPipeline) notifyLocked() { close(p.changed); p.changed = make(chan struct{}) }

// Submit transfers ownership only on success. Its context is the existing
// detached, bounded evidence window, so Stop cannot discard an accepted finding
// merely because its worker is waiting for queue capacity. No drop-on-full.
func (p *artifactPipeline) Submit(ctx context.Context, id string, data []byte) error {
	waited := false
	for {
		p.mu.Lock()
		var err error
		switch {
		case ctx.Err() != nil:
			err = ctx.Err()
		case p.closed:
			err = errArtifactPipelineClosed
		case len(data) > artifactio.MaxBytes || int64(len(data)) > p.stats.LimitBytes:
			err = errors.New("artifact exceeds publication budget")
		}
		if err != nil {
			p.stats.Rejected++
			p.mu.Unlock()
			return err
		}
		if p.stats.Pending < p.stats.LimitFiles && int64(len(data)) <= p.stats.LimitBytes-p.stats.PendingBytes {
			deadline, ok := ctx.Deadline()
			if !ok {
				deadline = time.Now().Add(10 * time.Second)
			}
			p.stats.Accepted++
			p.stats.Pending++
			p.stats.PendingBytes += int64(len(data))
			p.stats.PeakPending = max(p.stats.PeakPending, p.stats.Pending)
			p.stats.PeakPendingBytes = max(p.stats.PeakPendingBytes, p.stats.PendingBytes)
			// Capacity includes the in-flight job, so this cannot block while
			// holding mu. Close also holds mu before closing the channel.
			p.jobs <- artifactJob{findingID: id, data: data, deadline: deadline}
			p.mu.Unlock()
			return nil
		}
		if !waited {
			p.stats.Waits++
			waited = true
		}
		changed := p.changed
		p.mu.Unlock()
		select {
		case <-ctx.Done():
		case <-changed:
		}
	}
}

func (p *artifactPipeline) run() {
	defer close(p.done)
	var carry artifactJob
	haveCarry := false
	for {
		job, ok := carry, haveCarry
		carry, haveCarry = artifactJob{}, false
		if !ok {
			job, ok = <-p.jobs
		}
		if !ok {
			break
		}
		batch := []artifactJob{job}
		if p.publishBatch != nil {
			seen := map[string]bool{job.findingID: true}
		collect:
			for len(batch) < artifactio.MaxBatchFiles {
				select {
				case next, open := <-p.jobs:
					if !open {
						break collect
					}
					if seen[next.findingID] {
						// A rewrite must wait for the preceding file's receipt.
						carry, haveCarry = next, true
						break collect
					}
					seen[next.findingID] = true
					batch = append(batch, next)
				default:
					break collect // coalesce available work; no added timer/delay
				}
			}
		}
		var errs []error
		if p.publishBatch != nil {
			errs = p.publishBatch(batch)
		} else {
			// Queue residence uses the original bounded evidence window.
			ctx, cancel := context.WithDeadline(context.Background(), job.deadline)
			errs = []error{p.publish(ctx, job.findingID, job.data)}
			cancel()
		}
		p.mu.Lock()
		p.stats.Batches++
		p.stats.PeakBatch = max(p.stats.PeakBatch, len(batch))
		p.mu.Unlock()
		for i, completed := range batch {
			err := errs[i]
			if err != nil && p.onError != nil {
				p.onError(err)
			}
			p.mu.Lock()
			if err == nil {
				p.stats.Published++
			} else {
				p.stats.Failed++
			}
			p.stats.Pending--
			p.stats.PendingBytes -= int64(len(completed.data))
			p.notifyLocked()
			p.mu.Unlock()
		}
		clear(batch) // release completed JSON before blocking for the next job
		job.data = nil
	}
	p.mu.Lock()
	p.stats.Closed = true
	p.mu.Unlock()
}

func (p *artifactPipeline) Stats() model.ArtifactPipelineStats {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.stats
}

func (p *artifactPipeline) CloseAndWait() {
	p.mu.Lock()
	if !p.closed {
		p.closed = true
		close(p.jobs)
		p.notifyLocked()
	}
	p.mu.Unlock()
	<-p.done
}

func WithArtifactPipeline(cfg model.ArtifactPipelineConfig) EngineOption {
	return func(e *Engine) {
		if cfg.Validate() == nil {
			e.artifactPipeline = cfg
		}
	}
}
