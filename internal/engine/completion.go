package engine

import (
	"context"
	"errors"
	"sync"
	"time"

	"ffuuzz/internal/model"
)

type pendingCompletion struct {
	gate       chan struct{}
	persist    func(context.Context) error
	done       func()
	owned      bool
	bytes      int
	campaignID string
}

// A known rejection releases its draft, but still fails the publishing operation.
type rejectedCompletion struct{ error }

func (e rejectedCompletion) Unwrap() error { return e.error }

// Retry only idempotent database completion; accepted target work never repeats.
// Runtime polling and shutdown own retries, so construction creates no goroutines.
type completionQueue struct {
	mu       sync.Mutex
	pending  map[string]*pendingCompletion
	ordinary int
	bytes    int
	changed  chan struct{}
}

func newCompletionQueue() *completionQueue {
	return &completionQueue{pending: make(map[string]*pendingCompletion), changed: make(chan struct{})}
}

// Reserve before publishing finding metadata, so every accepted artifact owns a receipt slot.
// Waiting producers retain no queue entry and stop promptly with their campaign.
func (q *completionQueue) Reserve(ctx context.Context, key string) error {
	return q.reserve(ctx, key, 0, "", "")
}

// Retained draft JSON has its own admission budget in addition to receipt count.
func (q *completionQueue) reserve(ctx context.Context, key string, bytes int, companion, campaignID string) error {
	if bytes < 0 || bytes > 64<<20 {
		return errors.New("completion payload exceeds budget")
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		q.mu.Lock()
		if q.pending[key] != nil {
			q.mu.Unlock()
			return nil
		}
		needed := 1
		if companion != "" {
			needed++
		}
		if q.ordinary+needed <= 256 && bytes <= (64<<20)-q.bytes {
			q.pending[key] = &pendingCompletion{gate: make(chan struct{}, 1), bytes: bytes, campaignID: campaignID}
			q.ordinary += needed
			if companion != "" {
				q.pending[companion] = &pendingCompletion{gate: make(chan struct{}, 1)}
			}
			q.bytes += bytes
			q.mu.Unlock()
			return nil
		}
		changed := q.changed
		q.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-changed:
		}
	}
}

// A rejected or duplicate finding never consumes completion capacity.
func (q *completionQueue) ReleaseReservation(key string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if job := q.pending[key]; job != nil && job.persist == nil {
		delete(q.pending, key)
		q.bytes -= job.bytes
		q.ordinary--
		close(q.changed)
		q.changed = make(chan struct{})
	}
}

func (q *completionQueue) Try(ctx context.Context, key string, persist func(context.Context) error, done func()) error {
	return q.try(ctx, key, persist, done, false)
}

// Campaign admission and the single reproduction worker bound these receipts.
// Their owners cannot accept more work until pending completion is acknowledged.
func (q *completionQueue) TryOwned(ctx context.Context, key string, persist func(context.Context) error, done func()) error {
	return q.try(ctx, key, persist, done, true)
}

func (q *completionQueue) try(ctx context.Context, key string, persist func(context.Context) error, done func(), owned bool) error {
	q.mu.Lock()
	job := q.pending[key]
	if job == nil {
		if !owned && q.ordinary >= 256 {
			q.mu.Unlock()
			return errors.New("completion capacity reached")
		}
		job = &pendingCompletion{gate: make(chan struct{}, 1), persist: persist, done: done, owned: owned}
		q.pending[key] = job
		if !owned {
			q.ordinary++
		}
	}
	// Fill a reserved placeholder once; a late failure cannot overwrite known READY evidence.
	if job.persist == nil {
		job.persist, job.done = persist, done
	}
	q.mu.Unlock()
	return q.retry(ctx, key, job, 3)
}

func (q *completionQueue) retry(ctx context.Context, key string, job *pendingCompletion, attempts int) error {
	select {
	case job.gate <- struct{}{}:
		defer func() { <-job.gate }()
	case <-ctx.Done():
		return ctx.Err()
	}
	q.mu.Lock()
	current := q.pending[key]
	persist, done := job.persist, job.done
	q.mu.Unlock()
	if current != job || persist == nil {
		return nil
	}
	var err error
	for range attempts {
		if err = ctx.Err(); err != nil {
			return err
		}
		write, cancel := context.WithTimeout(ctx, 3*time.Second)
		err = persist(write)
		cancel()
		if errors.Is(err, model.ErrReproductionConflict) {
			err = nil
		}
		var rejected rejectedCompletion
		if err == nil || errors.As(err, &rejected) {
			q.mu.Lock()
			delete(q.pending, key)
			q.bytes -= job.bytes
			if !job.owned {
				q.ordinary--
				close(q.changed)
				q.changed = make(chan struct{})
			}
			q.mu.Unlock()
			if err == nil && done != nil {
				done()
			}
			return err
		}
	}
	return err
}

// Snapshot under a short lock; database work never blocks unrelated admission.
func (q *completionQueue) Flush(ctx context.Context) error {
	q.mu.Lock()
	jobs := make(map[string]*pendingCompletion, len(q.pending))
	for k, v := range q.pending {
		jobs[k] = v
	}
	q.mu.Unlock()
	var failures []error
	// Settle lifecycle state before potentially slow evidence acknowledgements.
	for _, owned := range []bool{true, false} {
		for key, job := range jobs {
			if job.owned == owned {
				if err := q.retry(ctx, key, job, 1); err != nil {
					failures = append(failures, err)
				}
			}
		}
	}
	return errors.Join(failures...)
}

func (q *completionQueue) Drain(ctx context.Context) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		q.mu.Lock()
		n := len(q.pending)
		q.mu.Unlock()
		if n == 0 {
			return nil
		}
		_ = q.Flush(ctx)
		q.mu.Lock()
		empty := len(q.pending) == 0
		q.mu.Unlock()
		if empty {
			return nil
		}
		timer := time.NewTimer(100 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

// Command retries address only their own pending receipt.
func (q *completionQueue) FlushKey(ctx context.Context, key string) error {
	q.mu.Lock()
	job := q.pending[key]
	q.mu.Unlock()
	if job == nil {
		return nil
	}
	return q.retry(ctx, key, job, 1)
}

func (q *completionQueue) hasDraft(id string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.pending["finding:"+id] != nil
}

// Run ownership is held until every uncertain metadata insertion has settled.
func (q *completionQueue) hasCampaignDrafts(id string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, job := range q.pending {
		if job.campaignID == id {
			return true
		}
	}
	return false
}
