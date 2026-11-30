package traffic

import (
	"context"
	"sync"
	"time"
)

// Limiter spaces request starts across every worker of a campaign. There is
// one initial permit; idle time does not accumulate a burst of permits.
type Limiter struct {
	mu         sync.Mutex
	interval   time.Duration
	last       time.Time
	next       time.Time
	pauseUntil time.Time
	changed    chan struct{}
	done       chan struct{}
	once       sync.Once
	parent     *Limiter // immutable shared process pacer, configured before use
}

func NewLimiter(rps int, parent ...*Limiter) *Limiter {
	l := &Limiter{done: make(chan struct{}), changed: make(chan struct{})}
	if len(parent) > 0 {
		l.parent = parent[0]
	}
	if rps > 0 {
		l.interval = time.Second / time.Duration(rps)
		if l.interval < time.Nanosecond {
			l.interval = time.Nanosecond
		}
	}
	return l
}

func (l *Limiter) Acquire(ctx context.Context) error {
	_, err := l.acquire(ctx, l.parent, 0, nil)
	return err
}

func (l *Limiter) acquire(ctx context.Context, parent *Limiter, interval time.Duration, slots *Controller) (func(), error) {
	var task *Controller
	if guard := HTTPGuardFromContext(ctx); slots != nil && guard != nil && guard.Lane != slots {
		task = guard.Lane
	}
	// Every path locks global, then task, then campaign. Deduplication also
	// covers the standalone task lane used by a guarded replay without a policy.
	pacers := make([]*Limiter, 0, 3)
	appendPacer := func(p *Limiter) {
		if p == nil {
			return
		}
		for _, existing := range pacers {
			if existing == p {
				return
			}
		}
		pacers = append(pacers, p)
	}
	appendPacer(parent)
	if parent == nil && slots != nil {
		appendPacer(slots.limiter)
	}
	if task != nil {
		appendPacer(task.limiter)
	}
	appendPacer(l)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		for _, p := range pacers {
			p.mu.Lock()
		}
		now := time.Now()
		wait := time.Duration(0)
		var err error
		var changed, done [3]<-chan struct{}
		for i, p := range pacers {
			select {
			case <-p.done:
				err = context.Canceled
			default:
			}
			wait = max(wait, p.next.Sub(now), p.pauseUntil.Sub(now))
			changed[i], done[i] = p.changed, p.done
		}
		// Pacing and both concurrency slots commit together; blocked queues
		// cannot bank task or campaign permits behind the process controller.
		var release func()
		var slotChanged, taskChanged, slotDone, taskDone <-chan struct{}
		if slots != nil {
			slotDone = slots.done
			if task != nil {
				taskDone = task.done
			}
			if wait <= 0 && err == nil {
				release, slotChanged, taskChanged, err = slots.tryEnterJoint(ctx, task)
			}
		}
		admitted := wait <= 0 && err == nil && (slots == nil || release != nil)
		if admitted {
			for _, p := range pacers {
				p.last = now
				delay := p.interval
				if p == l {
					delay = max(delay, interval)
				}
				p.next = now.Add(delay)
			}
		}
		for i := len(pacers) - 1; i >= 0; i-- {
			pacers[i].mu.Unlock()
		}
		if admitted {
			return release, nil
		}
		if err != nil {
			return nil, err
		}
		var timer *time.Timer
		var tick <-chan time.Time
		if wait > 0 {
			timer = time.NewTimer(wait)
			tick = timer.C
		}
		select {
		case <-ctx.Done():
			err = ctx.Err()
		case <-done[0]:
			err = context.Canceled
		case <-done[1]:
			err = context.Canceled
		case <-done[2]:
			err = context.Canceled
		case <-slotDone:
			err = context.Canceled
		case <-taskDone:
			err = context.Canceled
		case <-changed[0]:
		case <-changed[1]:
		case <-changed[2]:
		case <-slotChanged:
		case <-taskChanged:
		case <-tick:
		}
		if timer != nil {
			timer.Stop()
		}
		if err != nil {
			return nil, err
		}
	}
}

func (l *Limiter) Close() { l.once.Do(func() { close(l.done) }) }

// setRate wakes current waiters so a reduction/pause applies before their next
// permit. Recomputing from the last start preserves spacing without reserving
// future permits or accumulating an idle burst. The process cap stays intact.
func (l *Limiter) SetRate(rps float64, pauseUntil time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.setRateLocked(rps, pauseUntil)
}

func (l *Limiter) setRateLocked(rps float64, pauseUntil time.Time) {
	// Nonpositive rates retain NewLimiter's unpaced programmatic mode.
	l.interval = 0
	if rps > 0 {
		l.interval = max(time.Nanosecond, time.Duration(float64(time.Second)/rps))
	}
	if !l.last.IsZero() {
		l.next = l.last.Add(l.interval)
	}
	if pauseUntil.After(l.pauseUntil) {
		l.pauseUntil = pauseUntil
	}
	close(l.changed)
	l.changed = make(chan struct{})
}

func (l *Limiter) IdleRetention() time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	return max(time.Second, time.Until(l.next), time.Until(l.pauseUntil))
}

// Rate returns the current ceiling without exposing synchronization internals.
func (l *Limiter) Rate() float64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return float64(time.Second) / float64(max(time.Nanosecond, l.interval))
}
