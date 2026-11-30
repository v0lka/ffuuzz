package replayer

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptrace"
	"sync"
	"sync/atomic"
	"time"

	"ffuuzz/internal/traffic"
)

// TrafficPolicy is immutable once replay starts. Callbacks must be concurrent
// safe. Wait is called before each transport attempt, including redirects and
// retries of a reused connection; Observe reports actual writes and outcomes.
type TrafficPolicy struct {
	Wait             func(context.Context) error
	Observe          func(RequestEvent)
	Acquire          func(context.Context) (func(), error) // joint pacing and process concurrency
	Completed        func(ExchangeResult)                  // once per exchange, after body/error; observes only
	ControlCompleted func(string, ExchangeResult)          // opaque scope hash and existing restored control
	ControlObserved  func(string, ExchangeResult)          // statistical observation, independent of rate control
}

// ObserveControlResult is called only by controlled replay code, never for mutations.
func (r *Replayer) ObserveControlResult(scope string, result ExchangeResult) {
	if r.Traffic != nil && r.Traffic.ControlObserved != nil {
		r.Traffic.ControlObserved(scope, result)
	}
}

// Control completion is distinct from statistical observations and never sends traffic.
func (r *Replayer) ObserveControlCompletion(scope string, result ExchangeResult) {
	if r.Traffic != nil && r.Traffic.ControlCompleted != nil {
		r.Traffic.ControlCompleted(scope, result)
	}
}

type RequestEvent struct {
	Started   bool
	Sent      bool
	Response  bool
	Failed    bool
	Unsent    bool
	BodyError bool
	Rejected  bool
}

func (p *TrafficPolicy) observe(e RequestEvent) {
	if p != nil && p.Observe != nil {
		p.Observe(e)
	}
}

// replayBudget preserves the client's active request/body budget while pausing
// its clock in the campaign queue. Caller deadlines continue running normally.
type replayBudget struct {
	mu         sync.Mutex
	remaining  time.Duration
	started    time.Time
	timer      *time.Timer
	paused     bool
	closed     bool
	generation uint64
	cancel     context.CancelCauseFunc
	ctx        context.Context
	waited     atomic.Int64
	release    func()
	stopGuard  func() bool
}

func newReplayBudget(parent context.Context, timeout time.Duration) *replayBudget {
	ctx, cancel := context.WithCancelCause(parent)
	b := &replayBudget{remaining: timeout, paused: true, cancel: cancel, ctx: ctx}
	if guard := traffic.HTTPGuardFromContext(parent); guard != nil && guard.Context != nil {
		b.stopGuard = context.AfterFunc(guard.Context, func() { cancel(traffic.WrapHTTPGuardError(context.Cause(guard.Context))) })
		if err := guard.Context.Err(); err != nil {
			cancel(traffic.WrapHTTPGuardError(context.Cause(guard.Context)))
		}
	}
	return b
}

func (b *replayBudget) pause() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed || b.paused {
		return
	}
	b.generation++
	if b.timer != nil {
		b.timer.Stop()
		b.remaining -= time.Since(b.started)
		if b.remaining <= 0 {
			b.cancel(context.DeadlineExceeded)
		}
	}
	b.paused = true
}

func (b *replayBudget) resume() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed || !b.paused {
		return
	}
	b.paused = false
	b.started = time.Now()
	// A nonpositive original client timeout has no deadline.
	if b.remaining <= 0 {
		return
	}
	b.generation++
	generation := b.generation
	b.timer = time.AfterFunc(b.remaining, func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if !b.closed && !b.paused && generation == b.generation {
			b.cancel(context.DeadlineExceeded)
		}
	})
}

func (b *replayBudget) close() {
	b.mu.Lock()
	b.closed = true
	b.generation++
	if b.timer != nil {
		b.timer.Stop()
	}
	release := b.release
	b.release = nil
	b.mu.Unlock()
	if release != nil {
		release()
	}
	if b.stopGuard != nil {
		b.stopGuard()
	}
	b.cancel(context.Canceled)
}

func (b *replayBudget) addRelease(release func()) {
	if release == nil {
		return
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		release()
		return
	}
	previous := b.release
	b.release = sync.OnceFunc(func() {
		release()
		if previous != nil {
			previous()
		}
	})
	b.mu.Unlock()
}

func (b *replayBudget) wait(p *TrafficPolicy, req *http.Request) error {
	for {
		err, requeue := b.waitAdmission(p, req)
		if !requeue {
			return err
		}
	}
}

func (b *replayBudget) waitAdmission(p *TrafficPolicy, req *http.Request) (error, bool) {
	b.pause()
	// A retry or redirect starts a new attempt; pacing waits hold no network slot.
	b.mu.Lock()
	previous := b.release
	b.release = nil
	b.mu.Unlock()
	if previous != nil {
		previous()
	}
	start := time.Now()
	err := b.ctx.Err()
	guard := traffic.HTTPGuardFromContext(b.ctx)
	admission, marker := traffic.NewHTTPAdmission(b.ctx)
	if err == nil && guard != nil && guard.Check != nil {
		err = traffic.WrapHTTPGuardError(guard.Check(b.ctx, req))
	}
	if err == nil && p != nil && p.Wait != nil {
		err = p.Wait(admission)
	}
	if err == nil && p != nil && p.Acquire != nil {
		var release func()
		release, err = p.Acquire(admission)
		b.addRelease(release)
	} else if err == nil && guard != nil && guard.Lane != nil {
		var release func()
		release, err = guard.Lane.Acquire(admission)
		b.addRelease(release)
	}
	if err == nil && !marker.Recorded() {
		// A custom policy which bypasses joint admission cannot dispatch task traffic.
		err = traffic.WrapHTTPGuardError(traffic.ErrHTTPAdmissionChanged)
	}
	if err == nil && !marker.Valid() {
		b.waited.Add(int64(time.Since(start)))
		return nil, true // no durable attempt reserved; reacquire current limits
	}
	if err == nil && guard != nil && guard.Admit != nil {
		var release func()
		release, err = guard.Admit(b.ctx, req)
		err = traffic.WrapHTTPGuardError(err)
		b.addRelease(release)
	}
	if err == nil && !marker.Valid() {
		err = traffic.WrapHTTPGuardError(traffic.ErrHTTPAdmissionChanged) // reservation remains conservatively charged
	}
	b.waited.Add(int64(time.Since(start)))
	if err != nil {
		b.cancel(err)
		return err, false
	}
	b.resume()
	return b.ctx.Err(), false
}

func (b *replayBudget) normalize(err error, parent context.Context) error {
	var guarded *traffic.HTTPGuardError
	if err != nil && errors.As(context.Cause(b.ctx), &guarded) {
		// net/http may replace a denied hidden retry or a cancelled body read
		// with context.Canceled. Retain the trusted reason for session callers.
		return context.Cause(b.ctx)
	}
	if guard := traffic.HTTPGuardFromContext(b.ctx); err != nil && guard != nil && guard.Context != nil && guard.Context.Err() != nil {
		// The caller may already descend from the task root, in which case its
		// cancellation reaches b.ctx before the guard's AfterFunc can mark it.
		cause := context.Cause(b.ctx)
		if errors.Is(cause, guard.Context.Err()) || errors.Is(cause, context.Cause(guard.Context)) {
			return traffic.WrapHTTPGuardError(context.Cause(guard.Context))
		}
	}
	if err != nil && parent.Err() == nil && errors.Is(context.Cause(b.ctx), context.DeadlineExceeded) {
		return context.DeadlineExceeded
	}
	return err
}

func (b *replayBudget) elapsed(start time.Time) int64 {
	elapsed := time.Since(start) - time.Duration(b.waited.Load())
	if elapsed < 0 {
		elapsed = 0
	}
	return elapsed.Milliseconds()
}

type pacedTransport struct {
	base      http.RoundTripper
	policy    *TrafficPolicy
	budget    *replayBudget
	resetSent func()
}

func (t *pacedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	// A redirect may be cancelled in the queue before GetConn is called.
	// Its provenance must not reuse a preceding request's successful write.
	if t.resetSent != nil {
		t.resetSent()
	}
	t.policy.observe(RequestEvent{Started: true})
	if err := t.budget.wait(t.policy, req); err != nil {
		t.policy.observe(RequestEvent{Failed: true, Unsent: true})
		return nil, err
	}
	var mu sync.Mutex
	getConns := 0
	sent := false
	finish := func(response bool, err error) {
		mu.Lock()
		defer mu.Unlock()
		// Custom transports need not emit trace callbacks. Receiving a
		// response nevertheless proves that the request reached them.
		if response && !sent {
			sent = true
			t.policy.observe(RequestEvent{Sent: true})
		}
		t.policy.observe(RequestEvent{Response: response, Failed: err != nil, Unsent: !sent})
	}
	trace := &httptrace.ClientTrace{
		GetConn: func(string) {
			mu.Lock()
			getConns++
			retry := getConns > 1
			mu.Unlock()
			if retry {
				// net/http retried internally before returning a response.
				finish(false, errors.New("transport retry"))
				mu.Lock()
				sent = false
				mu.Unlock()
				if t.resetSent != nil {
					t.resetSent()
				}
				t.policy.observe(RequestEvent{Started: true})
				_ = t.budget.wait(t.policy, req) // cancellation reaches the transport through req.Context
			}
		},
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			if info.Err == nil {
				mu.Lock()
				if !sent {
					sent = true
					t.policy.observe(RequestEvent{Sent: true})
				}
				mu.Unlock()
			}
		},
	}
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), trace))
	resp, err := t.base.RoundTrip(req)
	finish(resp != nil, err)
	return resp, err
}
