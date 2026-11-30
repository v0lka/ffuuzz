// Package traffic provides protocol-independent process-wide admission and pacing.
package traffic

import (
	"context"
	"sync"
	"time"
)

type pacingKey struct{}

type pacing struct {
	child    *Limiter
	interval time.Duration
}

// WithPacing joins a request's local pacer to Controller.Acquire admission.
// The child is shared by related requests; the controller supplies the global parent.
func WithPacing(ctx context.Context, child *Limiter, interval time.Duration) context.Context {
	return context.WithValue(ctx, pacingKey{}, pacing{child, interval})
}

type Controller struct {
	mu             sync.Mutex
	changed        chan struct{}
	limiter        *Limiter
	active         int
	capacity       int
	generation     uint64
	limitsRevision int64
	done           chan struct{}
	once           sync.Once
}

func New(maxConcurrent, rps int) *Controller {
	return &Controller{changed: make(chan struct{}), limiter: NewLimiter(max(1, rps)), capacity: max(1, maxConcurrent), done: make(chan struct{})}
}
func (c *Controller) Limiter() *Limiter { return c.limiter }

// SetLimits changes future admission without revoking already active leases.
// Waiters wake after a reduction as well as an increase.
func (c *Controller) SetLimits(maxConcurrent, rps int) {
	c.setLimits(0, maxConcurrent, rps, false)
}

// SetLimitsVersion prevents a slow read from rolling back a newer task policy.
func (c *Controller) SetLimitsVersion(revision int64, maxConcurrent, rps int) {
	c.setLimits(revision, maxConcurrent, rps, true)
}

func (c *Controller) setLimits(revision int64, maxConcurrent, rps int, versioned bool) {
	c.limiter.mu.Lock()
	defer c.limiter.mu.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	if versioned {
		if revision < c.limitsRevision {
			return
		}
		c.limitsRevision = revision
	}
	capacity := max(1, maxConcurrent)
	interval := max(time.Nanosecond, time.Second/time.Duration(max(1, rps)))
	if c.capacity == capacity && c.limiter.interval == interval {
		return
	}
	c.capacity = capacity
	c.generation++
	close(c.changed)
	c.changed = make(chan struct{})
	c.limiter.setRateLocked(float64(max(1, rps)), time.Time{})
}

// Enter holds a slot through the full request/response lifetime.
func (c *Controller) Enter(ctx context.Context) (func(), error) {
	for {
		release, changed, err := c.tryEnter(ctx)
		if release != nil || err != nil {
			return release, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-c.done:
			return nil, context.Canceled
		case <-changed:
		}
	}
}

// Slot availability and its notification share a lock, preventing missed releases.
func (c *Controller) tryEnter(ctx context.Context) (func(), <-chan struct{}, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	select {
	case <-c.done:
		return nil, nil, context.Canceled
	default:
	}
	if c.active >= c.capacity {
		return nil, c.changed, nil
	}
	c.active++
	recordHTTPAdmission(ctx, c)
	return sync.OnceFunc(func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.active--
		close(c.changed)
		c.changed = make(chan struct{})
	}), nil, nil
}

// External protocols consume the same global permits as campaign child limiters.
func (c *Controller) Acquire(ctx context.Context) (func(), error) {
	if p, ok := ctx.Value(pacingKey{}).(pacing); ok && p.child != nil && p.child != c.limiter {
		return p.child.acquire(ctx, c.limiter, p.interval, c)
	}
	return c.limiter.acquire(ctx, nil, 0, c)
}

// A global controller and a task lane acquire both slots under the same lock
// order as their pacers. Neither slot is reserved while another queue waits.
func (c *Controller) tryEnterJoint(ctx context.Context, task *Controller) (func(), <-chan struct{}, <-chan struct{}, error) {
	if task == nil || task == c {
		release, changed, err := c.tryEnter(ctx)
		return release, changed, nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	task.mu.Lock()
	defer task.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, nil, nil, err
	}
	select {
	case <-c.done:
		return nil, nil, nil, context.Canceled
	case <-task.done:
		return nil, nil, nil, context.Canceled
	default:
	}
	if c.active >= c.capacity || task.active >= task.capacity {
		return nil, c.changed, task.changed, nil
	}
	c.active++
	task.active++
	recordHTTPAdmission(ctx, task)
	return sync.OnceFunc(func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		task.mu.Lock()
		defer task.mu.Unlock()
		c.active--
		task.active--
		close(c.changed)
		c.changed = make(chan struct{})
		close(task.changed)
		task.changed = make(chan struct{})
	}), nil, nil, nil
}
func (c *Controller) Close(context.Context) error {
	c.once.Do(func() {
		c.mu.Lock()
		close(c.done)
		c.mu.Unlock()
		c.limiter.Close()
	})
	return nil
}
