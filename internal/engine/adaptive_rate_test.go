package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/replayer"
	"github.com/rs/zerolog"
)

func rateResponse(status int, duration int64) replayer.ExchangeResult {
	return replayer.ExchangeResult{Exchange: model.Exchange{Request: model.RequestData{Method: "GET", Path: "/original"}}, RequestSent: true, StatusCode: status, DurationMs: duration, TimeoutMs: 1000, RespHeaders: make(http.Header)}
}

// Unit fixtures supply distinct logical scopes. Integration tests exercise
// the real baseline key, including preparation and extraction configuration.
func observeRateControl(a *adaptiveRate, r replayer.ExchangeResult) {
	data, _ := json.Marshal(struct {
		Request model.RequestData
		Timeout int64
	}{r.Exchange.Request, r.TimeoutMs})
	a.observeControl(string(data), r)
}

func TestAdaptiveRateIgnoresCandidateFindingsAndCancelledOrUnsentWork(t *testing.T) {
	l := NewLimiter(100)
	defer l.Close()
	a := newAdaptiveRate(l, 100, model.AdaptiveRateStats{})
	for _, status := range []int{0, 400, 401, 403, 500, 502, 503, 504} {
		r := rateResponse(status, 900)
		if status == 0 {
			r.Err = context.DeadlineExceeded
		}
		for range 20 {
			a.observeResult(r)
		}
	}
	for _, kind := range []string{"cancelled", "unsent"} {
		r := rateResponse(429, 10)
		if kind == "cancelled" {
			r.ContextErr = context.Canceled
		} else {
			r.RequestSent = false
		}
		a.observeResult(r)
		observeRateControl(a, r)
	}
	if s := a.snapshot(); s.CurrentRPS != 100 || s.Reductions != 0 || s.OverloadSignals != 0 || s.ControlSamples != 0 {
		t.Fatalf("candidate/cancellation changed pacing: %+v", s)
	}
}

func TestAdaptiveRateBackpressureRecoveryAndBounds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := NewLimiter(80)
		defer l.Close()
		a := newAdaptiveRate(l, 80, model.AdaptiveRateStats{})
		r := rateResponse(429, 5)
		for range 32 {
			a.observeResult(r)
		}
		if s := a.snapshot(); s.CurrentRPS != 40 || s.Reductions != 1 || s.OverloadSignals != 32 || s.LastReason != "http_429" {
			t.Fatal(s)
		}
		for range 12 {
			time.Sleep(time.Second)
			a.observeResult(r)
		}
		if s := a.snapshot(); s.CurrentRPS != 5 || s.Reductions != 4 {
			t.Fatalf("floor: %+v", s)
		}
		good := rateResponse(200, 5)
		for range 8 {
			a.observeResult(good)
		}
		if a.snapshot().Recoveries != 0 {
			t.Fatal("recovered before healthy cooldown")
		}
		for range 20 {
			time.Sleep(adaptiveRecovery)
			for range 8 {
				a.observeResult(good)
			}
		}
		if s := a.snapshot(); s.CurrentRPS != 80 || s.Recoveries != 10 || s.PauseUntil != "" {
			t.Fatalf("recovery: %+v", s)
		}
	})
}

func TestAdaptiveRateControlDegradationRequiresFreshReferenceAndRepeatedSamples(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := NewLimiter(100)
		defer l.Close()
		a := newAdaptiveRate(l, 100, model.AdaptiveRateStats{})
		// A normally slow or failing endpoint is not itself overload evidence.
		for range 8 {
			observeRateControl(a, rateResponse(500, 900))
		}
		for range 3 {
			observeRateControl(a, rateResponse(200, 300))
		}
		for range 3 {
			observeRateControl(a, rateResponse(200, 400))
		}
		if a.snapshot().Reductions != 0 {
			t.Fatal("normal variance lowered rate")
		}
		for _, ms := range []int64{1500, 310, 1500} {
			observeRateControl(a, rateResponse(200, ms))
		}
		if s := a.snapshot(); s.CurrentRPS != 50 || s.LastReason != "control_latency" {
			t.Fatalf("latency: %+v", s)
		}
		time.Sleep(time.Second)
		for range 3 {
			observeRateControl(a, rateResponse(500, 10))
		}
		if s := a.snapshot(); s.CurrentRPS != 25 || s.LastReason != "control_failures" {
			t.Fatalf("failures: %+v", s)
		}
	})
}

func TestAdaptiveRateScopesAndBoundsControlHistory(t *testing.T) {
	l := NewLimiter(100)
	defer l.Close()
	a := newAdaptiveRate(l, 100, model.AdaptiveRateStats{})
	r := rateResponse(200, 5)
	for range 3 {
		observeRateControl(a, r)
	}
	for i := range adaptiveMaxControls + 20 {
		other := rateResponse(200, 900)
		other.Exchange.Request.Headers = http.Header{"Authorization": {fmt.Sprintf("private-%d", i)}}
		observeRateControl(a, other)
	}
	if len(a.controls) != adaptiveMaxControls || a.snapshot().Reductions != 0 {
		t.Fatalf("mixed auth contexts/unbounded history: %+v count=%d", a.snapshot(), len(a.controls))
	}
	for range 3 {
		observeRateControl(a, rateResponse(200, 2000))
	}
	if a.snapshot().Reductions != 0 {
		t.Fatal("evicted context reused a stale reference")
	}
}

func TestAdaptiveRetryAfterUntrustedInputs(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	for _, tc := range []struct {
		value string
		delay time.Duration
		valid bool
	}{
		{"", 0, false}, {"-1", 0, false}, {"1.2", 0, false}, {"+1", 0, false}, {"0", 0, true}, {" 2 ", 2 * time.Second, true},
		{"99999999999999999999999999999999999999999999", adaptiveMaxPause, true},
		{strings.Repeat("9", 129), 0, false}, {"not a date", 0, false},
		{now.Add(10 * time.Second).Format(http.TimeFormat), 10 * time.Second, true},
		{now.Add(time.Hour).Format(http.TimeFormat), adaptiveMaxPause, true},
		{now.Add(-time.Hour).Format(http.TimeFormat), 0, true},
	} {
		d, valid := retryDelay(tc.value, now)
		if d != tc.delay || valid != tc.valid {
			t.Errorf("%q: delay=%v valid=%v", tc.value, d, valid)
		}
	}
}

func TestAdaptiveRetryAfterEnforcesPauseAndSeparatesCampaigns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		registry := newCampaignTrafficRegistry(&mockCampaignStore{}, zerolog.Nop())
		registry.global, registry.adaptive = NewLimiter(100), true
		defer registry.global.Close()
		one, releaseOne := registry.forCampaign("one", 100)
		defer checkTrafficRelease(t, releaseOne)
		two, releaseTwo := registry.forCampaign("two", 0)
		defer checkTrafficRelease(t, releaseTwo)
		r := rateResponse(503, 2)
		r.RespHeaders.Set("Retry-After", "99999999999999999999999999")
		one.policy.Completed(r)
		if two.rate.snapshot().CurrentRPS != 100 {
			t.Fatal("other campaign was throttled")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 29*time.Second)
		defer cancel()
		if err := one.policy.Wait(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("ignored pause: %v", err)
		}
		// Reproduction shares the live pause and controller.
		policy, release, err := registry.forReproduce(context.Background(), "one")
		if err != nil {
			t.Fatal(err)
		}
		defer checkTrafficRelease(t, release)
		if policy != one.policy {
			t.Fatal("reproduction bypassed adaptive controller")
		}
		time.Sleep(time.Second)
		if err := policy.Wait(context.Background()); err != nil {
			t.Fatal(err)
		}
		if s := one.tracker.snapshot(); s.AdaptiveRate.CurrentRPS != 50 || s.AdaptiveRate.PauseUntil != "" {
			t.Fatal(s)
		}
	})
}

func TestAdaptiveAdjacentJobsKeepServerPause(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		registry := newCampaignTrafficRegistry(&mockCampaignStore{}, zerolog.Nop())
		registry.global, registry.adaptive = NewLimiter(100), true
		one, release := registry.forCampaign("one", 0)
		r := rateResponse(429, 2)
		r.RespHeaders.Set("Retry-After", "20")
		one.policy.Completed(r)
		checkTrafficRelease(t, release)
		time.Sleep(2 * time.Second)
		oneAgain, release := registry.forCampaign("one", 0)
		defer checkTrafficRelease(t, release)
		if oneAgain != one {
			t.Fatal("adjacent job reset adaptive state")
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := oneAgain.policy.Wait(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("adjacent job bypassed pause: %v", err)
		}
	})
}

func TestAdaptiveDisabledAndPersistedCounters(t *testing.T) {
	e := NewEngine(&mockCampaignStore{}, &mockFindingStore{}, &mockArtifactStore{}, nil, t.TempDir(), zerolog.Nop(), WithRuntimeLimits(model.RuntimeLimits{MaxCampaigns: 1, MaxWorkers: 1, RPS: 100}))
	traffic, release := e.traffic.forCampaign("disabled", 0)
	defer checkTrafficRelease(t, release)
	if traffic.rate != nil || traffic.policy.Completed != nil || traffic.tracker.snapshot().AdaptiveRate.Enabled {
		t.Fatal("disabled setting ignored")
	}
	l := NewLimiter(100)
	defer l.Close()
	previous := model.AdaptiveRateStats{Reductions: 7, Recoveries: 2, ControlSamples: 100, OverloadSignals: 10, CurrentRPS: 4, PauseUntil: "untrusted"}
	a := newAdaptiveRate(l, 100, previous)
	s := a.snapshot()
	if s.Reductions != 7 || s.Recoveries != 2 || s.ControlSamples != 100 || s.OverloadSignals != 10 || s.CurrentRPS != 100 || s.PauseUntil != "" {
		t.Fatal(s)
	}
}

func TestAdaptiveRateConcurrentObservation(t *testing.T) {
	l := NewLimiter(100)
	defer l.Close()
	a := newAdaptiveRate(l, 100, model.AdaptiveRateStats{})
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				a.observeResult(rateResponse(429, 1))
				observeRateControl(a, rateResponse(200, 5))
				_ = a.snapshot()
			}
		}()
	}
	wg.Wait()
	if s := a.snapshot(); s.Reductions != 1 || s.ControlSamples != 320 || s.OverloadSignals != 320 {
		t.Fatal(s)
	}
}

func TestLimiterDynamicRateWakesWaitersAndKeepsParentCap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		global := NewLimiter(20)
		defer global.Close()
		l := NewLimiter(100, global)
		defer l.Close()
		if err := l.Acquire(context.Background()); err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		done := make(chan error, 1)
		go func() { done <- l.Acquire(context.Background()) }()
		synctest.Wait()
		l.SetRate(1, time.Now().Add(2*time.Second))
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if time.Since(start) != 2*time.Second {
			t.Fatal("pending waiter ignored new rate/pause")
		}
		l.SetRate(1000, time.Time{})
		start = time.Now()
		if err := l.Acquire(context.Background()); err != nil {
			t.Fatal(err)
		}
		if time.Since(start) != 50*time.Millisecond {
			t.Fatal("rate recovery bypassed process cap")
		}
	})
}

func TestAdaptiveRestartRestoresBoundedSchedulingWithoutHistoricalControls(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &executionCampaignStore{mockCampaignStore: &mockCampaignStore{}, config: model.CampaignConfig{Limits: model.CampaignLimits{RPS: 100}}}
		registry := newCampaignTrafficRegistry(store, zerolog.Nop())
		registry.global, registry.adaptive = NewLimiter(100), true
		traffic, release := registry.forCampaign("one", 100)
		r := rateResponse(429, 5)
		r.RespHeaders.Set("Retry-After", "20")
		traffic.policy.Completed(r)
		checkTrafficRelease(t, release)
		restarted := newCampaignTrafficRegistry(store, zerolog.Nop())
		restarted.global, restarted.adaptive = NewLimiter(100), true
		policy, finish, err := restarted.forReproduce(context.Background(), "one")
		if err != nil {
			t.Fatal(err)
		}
		defer checkTrafficRelease(t, finish)
		if state := restarted.entries["one"].rate; state.snapshot().CurrentRPS != 50 || len(state.controls) != 0 {
			t.Fatal("lost rate or restored historical measurements")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 19*time.Second)
		defer cancel()
		if err := policy.Wait(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("restart bypassed persisted pause: %v", err)
		}
		time.Sleep(time.Second)
		if err := policy.Wait(context.Background()); err != nil {
			t.Fatal(err)
		}
		// Even corrupt/future stored deadlines cannot exceed the pause cap.
		l := NewLimiter(100)
		defer l.Close()
		a := newAdaptiveRate(l, 100, model.AdaptiveRateStats{Enabled: true, CurrentRPS: 0.001, PauseUntil: time.Now().Add(24 * time.Hour).Format(time.RFC3339Nano)})
		s := a.snapshot()
		until, err := time.Parse(time.RFC3339Nano, s.PauseUntil)
		if err != nil || s.CurrentRPS != 6.25 || time.Until(until) != adaptiveMaxPause {
			t.Fatalf("unbounded restored state: %+v %v", s, err)
		}
	})
}

func TestAdaptiveRegistryBoundsIdleHistories(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newCampaignTrafficRegistry(&mockCampaignStore{}, zerolog.Nop())
		r.global, r.adaptive = NewLimiter(100), true
		live, releaseLive := r.forCampaign("active", 100)
		defer checkTrafficRelease(t, releaseLive)
		for i := range maxIdleCampaignTraffic + 10 {
			traffic, release := r.forCampaign(fmt.Sprint(i), 100)
			traffic.policy.Completed(rateResponse(429, 5))
			checkTrafficRelease(t, release)
			time.Sleep(time.Millisecond)
		}
		if len(r.entries) != maxIdleCampaignTraffic+1 || r.entries["active"] != live {
			t.Fatal("unbounded cache or evicted active campaign")
		}
		if _, ok := r.entries["0"]; ok {
			t.Fatal("oldest idle history retained")
		}
	})
}

func BenchmarkAdaptiveRate(b *testing.B) {
	for _, control := range []bool{false, true} {
		b.Run(fmt.Sprint("control=", control), func(b *testing.B) {
			l := NewLimiter(100)
			defer l.Close()
			a := newAdaptiveRate(l, 100, model.AdaptiveRateStats{})
			r := rateResponse(200, 5)
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				if control {
					a.observeControl("already-hashed-baseline-scope", r)
				} else {
					a.observeResult(r)
				}
			}
		})
	}
}
