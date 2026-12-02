package engine

import (
	"context"
	"errors"
	"sync"
	"time"

	"ffuuzz/internal/model"
)

// Infrastructure may coalesce inserts without changing detector or triage logic.
type findingBatchStore interface {
	CreateBatchWithArtifacts(context.Context, []model.Finding, []model.Artifact) []error
}

type findingInsertJob struct {
	finding  model.Finding
	artifact model.Artifact
	result   chan error
}

// An unbuffered handoff retains at most 16 accepted findings per campaign.
// Producers keep ownership until acknowledgement; no mutable input is borrowed
// after Submit returns, including when a request or campaign is cancelled.
type findingBatcher struct {
	jobs    chan findingInsertJob
	closing chan struct{}
	done    chan struct{}
	once    sync.Once
	publish func(context.Context, []model.Finding, []model.Artifact) []error
}

func newFindingBatcher(store findingBatchStore) *findingBatcher {
	p := &findingBatcher{jobs: make(chan findingInsertJob), closing: make(chan struct{}), done: make(chan struct{}), publish: store.CreateBatchWithArtifacts}
	go p.run()
	return p
}

func (p *findingBatcher) Submit(ctx context.Context, f model.Finding, a model.Artifact) error {
	// Cancellation before handoff has no database effect and needs no drain.
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case <-p.closing:
		return errors.New("finding batcher closed")
	default:
	}
	job := findingInsertJob{finding: f, artifact: a, result: make(chan error, 1)}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-p.closing:
		return errors.New("finding batcher closed")
	case p.jobs <- job:
	}
	// Accepted inserts get a bounded commit window; never abandon a success
	// merely because Stop arrived while the database was committing it.
	return <-job.result
}

func (p *findingBatcher) run() {
	defer close(p.done)
	for {
		var first findingInsertJob
		select {
		case <-p.closing:
			return
		case first = <-p.jobs:
		}
		jobs := []findingInsertJob{first}
	collect:
		for len(jobs) < 16 {
			select {
			case job := <-p.jobs:
				jobs = append(jobs, job)
			default:
				break collect // coalesce waiting workers without a batching timer
			}
		}
		findings, artifacts := make([]model.Finding, len(jobs)), make([]model.Artifact, len(jobs))
		for i, job := range jobs {
			findings[i], artifacts[i] = job.finding, job.artifact
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		results := p.publish(ctx, findings, artifacts)
		cancel()
		// A malformed adapter response must not strand workers or imply success.
		if len(results) != len(jobs) {
			results = make([]error, len(jobs))
			for i := range results {
				results[i] = errors.New("invalid finding batch acknowledgement")
			}
		}
		for i, job := range jobs {
			job.result <- results[i]
		}
	}
}

// Shutdown rejects new handoffs and waits for the active bounded transaction.
func (p *findingBatcher) CloseAndWait() {
	p.once.Do(func() { close(p.closing) })
	<-p.done
}

func WithFindingBatching(enabled bool) EngineOption {
	return func(e *Engine) { e.batchFindings = enabled }
}
