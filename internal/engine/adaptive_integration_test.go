package engine

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/replayer"
	"ffuuzz/internal/triage"
	"github.com/rs/zerolog"
)

type adaptiveTransport func(*http.Request) (*http.Response, error)

func (f adaptiveTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestAdaptiveExistingFreshControlsDriveLatencyWithoutExtraRequests(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		n := calls.Add(1)
		if req.URL.Path != "/original" {
			t.Error("restored request changed")
		}
		if n <= 3 {
			time.Sleep(5 * time.Millisecond)
		} else {
			time.Sleep(300 * time.Millisecond)
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer server.Close()
	rep := replayer.New(nil, zerolog.Nop())
	l := NewLimiter(100)
	defer l.Close()
	a := newAdaptiveRate(l, 100, model.AdaptiveRateStats{})
	rep.Traffic = &replayer.TrafficPolicy{Wait: l.Acquire, Completed: a.observeResult, ControlCompleted: a.observeControl}
	session := model.RecordingSession{Entries: []model.Exchange{{RequestID: "same-target", Request: model.RequestData{Method: "GET", Path: "/original"}}}}
	for range 2 {
		baseline, err := triage.NewTriager().CollectFormalBaseline(context.Background(), session, 0, server.URL, time.Second, nil, false, controlHealthReplayer{rep: rep, index: 0}, zerolog.Nop())
		if err != nil || baseline == nil {
			t.Fatalf("baseline result changed: %v %+v", err, baseline)
		}
	}
	if s := a.snapshot(); calls.Load() != 6 || s.ControlSamples != 6 || s.CurrentRPS != 50 || s.LastReason != "control_latency" {
		t.Fatalf("requests=%d state=%+v", calls.Load(), s)
	}
}

func TestAdaptiveRealHTTPRetryAfterSharesReproductionAndPersistsStats(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(429)
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer server.Close()
	store := &executionCampaignStore{mockCampaignStore: &mockCampaignStore{}}
	registry := newCampaignTrafficRegistry(store, zerolog.Nop())
	registry.global, registry.adaptive = NewLimiter(100), true
	traffic, release := registry.forCampaign("one", 100)
	rep := replayer.New(nil, zerolog.Nop())
	rep.Traffic = traffic.policy
	ex := model.Exchange{Request: model.RequestData{Method: "GET", Path: "/"}}
	if r := rep.ReplayExchange(context.Background(), ex, server.URL, replayer.NewWorkerContext(100*time.Millisecond, zerolog.Nop())); r.StatusCode != 429 || r.Err != nil {
		t.Fatal(r)
	}
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Millisecond)
	r := rep.ReplayExchange(ctx, ex, server.URL, nil)
	cancel()
	if r.RequestSent || r.Err == nil || calls.Load() != 1 {
		t.Fatal("queued cancellation reached target")
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	policy, releaseReplay, err := registry.forReproduce(context.Background(), "one")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := releaseReplay(); err != nil {
			t.Error(err)
		}
	}()
	if policy != traffic.policy {
		t.Fatal("reproduction reset controller")
	}
	r = rep.ReplayExchange(context.Background(), ex, server.URL, replayer.NewWorkerContext(100*time.Millisecond, zerolog.Nop()))
	if r.Err != nil || r.StatusCode != 200 || r.DurationMs >= 100 || time.Since(start) < 900*time.Millisecond {
		t.Fatalf("pause/budget mismatch: result=%+v wall=%v", r, time.Since(start))
	}
	if err := releaseReplay(); err != nil {
		t.Fatal(err)
	}
	store.mu.Lock()
	s := store.trafficSnapshot
	store.mu.Unlock()
	if calls.Load() != 2 || s.RequestsAttempted != 3 || s.RequestsSent != 2 || s.RequestsUnsent != 1 || s.AdaptiveRate.Reductions != 1 || s.AdaptiveRate.CurrentRPS != 50 || s.AdaptiveRate.PauseUntil != "" {
		t.Fatalf("lost stats: calls=%d stats=%+v", calls.Load(), s)
	}
}

func TestControlHealthObserverSkipsPreparationAndUnreachedTarget(t *testing.T) {
	var samples, calls int
	rep := replayer.New(&http.Client{Timeout: time.Second, Transport: adaptiveTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.URL.Path == "/unreachable" {
			return nil, context.DeadlineExceeded
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("ok")), Request: req}, nil
	})}, zerolog.Nop())
	var scopes []string
	rep.Traffic = &replayer.TrafficPolicy{ControlCompleted: func(scope string, r replayer.ExchangeResult) {
		samples++
		scopes = append(scopes, scope)
		if r.Exchange.Request.Path != "/original" {
			t.Fatal("sampled preparation")
		}
	}}
	wrapper := controlHealthReplayer{rep: rep, index: 1}
	session := model.RecordingSession{Entries: []model.Exchange{{Request: model.RequestData{Method: "GET", Path: "/prep"}}, {Request: model.RequestData{Method: "GET", Path: "/original"}}}}
	results, err := wrapper.ReplayIsolatedSession(context.Background(), session, "http://example.test", time.Second, nil)
	if err != nil || len(results) != 2 || calls != 2 || samples != 1 {
		t.Fatalf("changed replay: %v results=%d calls=%d samples=%d", err, len(results), calls, samples)
	}
	// Same endpoint and body with a different login prefix has a different
	// measurement identity. The opaque hash never contains the credentials.
	session.Entries[0].Request.Headers = http.Header{"Authorization": {"private-login"}}
	_, _ = wrapper.ReplayIsolatedSession(context.Background(), session, "http://example.test", time.Second, nil)
	if samples != 2 || scopes[0] == scopes[1] || len(scopes[1]) != 64 || strings.Contains(scopes[1], "private") {
		t.Fatal("preparation/auth context was conflated or exposed")
	}
	session.Entries[0].Request.Path = "/unreachable"
	_, _ = wrapper.ReplayIsolatedSession(context.Background(), session, "http://example.test", time.Second, nil)
	if samples != 2 {
		t.Fatal("sampled an unreached restored target")
	}
}
