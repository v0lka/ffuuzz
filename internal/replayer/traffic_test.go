package replayer

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/rs/zerolog"
)

type trafficEvents struct {
	mu                                                             sync.Mutex
	started, sent, responses, failed, unsent, bodyErrors, rejected int
}

func (e *trafficEvents) observe(v RequestEvent) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if v.Started {
		e.started++
	}
	if v.Sent {
		e.sent++
	}
	if v.Response {
		e.responses++
	}
	if v.Failed {
		e.failed++
	}
	if v.Unsent {
		e.unsent++
	}
	if v.BodyError {
		e.bodyErrors++
	}
	if v.Rejected {
		e.rejected++
	}
}

func trafficWait(delay time.Duration) func(context.Context) error {
	return func(ctx context.Context) error {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-timer.C:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func TestTrafficQueueExcludedFromRedirectBudgetAndLatency(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(5 * time.Millisecond)
		if r.URL.Path == "/start" {
			http.Redirect(w, r, "/final", http.StatusFound)
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer server.Close()
	events := &trafficEvents{}
	rep := New(&http.Client{Timeout: 80 * time.Millisecond}, zerolog.Nop())
	rep.Traffic = &TrafficPolicy{Wait: trafficWait(100 * time.Millisecond), Observe: events.observe}
	start := time.Now()
	r := rep.ReplayExchange(context.Background(), model.Exchange{Request: model.RequestData{Method: "GET", Path: "/start"}}, server.URL, nil)
	if r.Err != nil || r.StatusCode != 200 || !r.RequestSent || string(r.RespBody) != "ok" {
		t.Fatalf("queue changed replay outcome: %+v", r)
	}
	if wall := time.Since(start); wall < 200*time.Millisecond {
		t.Fatalf("redirect bypassed queue: %v", wall)
	}
	if r.DurationMs >= 80 || r.TimeoutMs != 80 || r.ContextErr != nil {
		t.Fatalf("queue leaked into active measurements: %+v", r)
	}
	if events.started != 2 || events.sent != 2 || events.responses != 2 || events.failed != 0 || events.unsent != 0 {
		t.Fatalf("redirect events: %+v", events)
	}
}

func TestTrafficQueueCancellationNeverSendsOrCreatesTargetTimeout(t *testing.T) {
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	defer server.Close()
	events := &trafficEvents{}
	rep := New(&http.Client{Timeout: 10 * time.Millisecond}, zerolog.Nop())
	rep.Traffic = &TrafficPolicy{Wait: trafficWait(time.Second), Observe: events.observe}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	r := rep.ReplayExchange(ctx, model.Exchange{Request: model.RequestData{Method: "GET", Path: "/"}}, server.URL, nil)
	if !errors.Is(r.Err, context.DeadlineExceeded) || !errors.Is(r.ContextErr, context.DeadlineExceeded) || r.RequestSent || r.FailurePhase != PhaseBeforeRequest || calls.Load() != 0 {
		t.Fatalf("queue cancellation: %+v, calls=%d", r, calls.Load())
	}
	if events.started != 1 || events.failed != 1 || events.unsent != 1 || events.sent != 0 {
		t.Fatalf("cancelled events: %+v", events)
	}
}

func TestTrafficBodyTimeoutPreservesDetectorProvenance(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer server.Close()
	events := &trafficEvents{}
	rep := New(&http.Client{Timeout: 30 * time.Millisecond}, zerolog.Nop())
	rep.Traffic = &TrafficPolicy{Wait: trafficWait(70 * time.Millisecond), Observe: events.observe}
	r := rep.ReplayExchange(context.Background(), model.Exchange{Request: model.RequestData{Method: "GET", Path: "/"}}, server.URL, nil)
	if !errors.Is(r.Err, context.DeadlineExceeded) || !r.RequestSent || r.ContextErr != nil || r.FailurePhase != PhaseResponseBody || r.TimeoutMs != 30 {
		t.Fatalf("body timeout provenance: %+v", r)
	}
	if r.DurationMs < 25 || r.DurationMs > 80 {
		t.Fatalf("queue affected response duration: %d", r.DurationMs)
	}
	if events.started != 1 || events.sent != 1 || events.responses != 1 || events.bodyErrors != 1 || events.failed != 0 {
		t.Fatalf("body events: %+v", events)
	}
}

func TestTrafficIncludesTransparentTransportRetry(t *testing.T) {
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 2 {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close()
			}
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer server.Close()
	events := &trafficEvents{}
	var waits atomic.Int64
	rep := New(server.Client(), zerolog.Nop())
	rep.Traffic = &TrafficPolicy{Wait: func(context.Context) error { waits.Add(1); return nil }, Observe: events.observe}
	ex := model.Exchange{Request: model.RequestData{Method: "GET", Path: "/"}}
	for i := 0; i < 2; i++ {
		r := rep.ReplayExchange(context.Background(), ex, server.URL, nil)
		if r.Err != nil || r.StatusCode != 200 {
			t.Fatalf("request %d: %+v", i, r)
		}
	}
	if calls.Load() != 3 || waits.Load() != 3 || events.started != 3 || events.sent != 3 || events.responses != 2 || events.failed != 1 || events.unsent != 0 {
		t.Fatalf("hidden retry bypassed accounting: calls=%d waits=%d events=%+v", calls.Load(), waits.Load(), events)
	}
}

func TestTrafficRejectedRequestIsNotSent(t *testing.T) {
	events := &trafficEvents{}
	rep := New(nil, zerolog.Nop())
	rep.Traffic = &TrafficPolicy{Observe: events.observe}
	r := rep.ReplayExchange(context.Background(), model.Exchange{Request: model.RequestData{Method: "BAD\nMETHOD", Path: "/"}}, "http://example.invalid", nil)
	if r.Err == nil || r.RequestSent || events.rejected != 1 || events.started != 0 || events.sent != 0 {
		t.Fatalf("rejected request: %+v events=%+v", r, events)
	}
}

func TestTrafficCancelledRedirectDoesNotReusePreviousSentEvidence(t *testing.T) {
	var calls, waits atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Redirect(w, r, "/final", http.StatusFound)
	}))
	defer server.Close()
	events := &trafficEvents{}
	rep := New(nil, zerolog.Nop())
	rep.Traffic = &TrafficPolicy{Observe: events.observe, Wait: func(ctx context.Context) error {
		if waits.Add(1) == 1 {
			return nil
		}
		return trafficWait(time.Second)(ctx)
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	r := rep.ReplayExchange(ctx, model.Exchange{Request: model.RequestData{Method: "GET", Path: "/start"}}, server.URL, nil)
	if r.Err == nil || r.RequestSent || r.FailurePhase != PhaseBeforeRequest || r.ContextErr == nil || calls.Load() != 1 || events.sent != 1 || events.unsent != 1 || events.started != 2 {
		t.Fatalf("redirect inherited sent evidence: %+v wire=%d events=%+v", r, calls.Load(), events)
	}
}
