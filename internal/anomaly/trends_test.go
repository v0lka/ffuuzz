package anomaly

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"ffuuzz/internal/model"
	"ffuuzz/internal/replayer"
)

func trendResult(ms int64, status int) replayer.ExchangeResult {
	return replayer.ExchangeResult{RequestSent: true, StatusCode: status, DurationMs: ms}
}

// Gradual degradation is observable without making it a confirmed vulnerability.
func TestControlTrendGradualShiftRecoveryAndIsolation(t *testing.T) {
	tracker := NewControlTrendTracker(model.ControlTrends{})
	for range trendWarmup {
		tracker.Observe("private-target-auth", trendResult(100, 200))
	}
	for i := 0; i < 30; i++ {
		tracker.Observe("private-target-auth", trendResult(int64(100+4*i), 200))
	}
	s := tracker.Snapshot()
	if len(s.Scopes) != 1 || !s.Scopes[0].LatencyActive || s.Signals != 1 || s.Scopes[0].BaselineMs != 100 || strings.Contains(s.Scopes[0].Scope, "private") {
		t.Fatalf("missing frozen-baseline signal: %+v", s)
	}
	for range 12 {
		tracker.Observe("private-target-auth", trendResult(100, 503))
	}
	if !tracker.Snapshot().Scopes[0].ErrorsActive {
		t.Fatal("error trend missing")
	}
	for range 30 {
		tracker.Observe("private-target-auth", trendResult(100, 200))
	}
	s = tracker.Snapshot()
	if s.Scopes[0].LatencyActive || s.Scopes[0].ErrorsActive || s.Recoveries != 2 {
		t.Fatalf("missing recovery: %+v", s)
	}
	// Neither another credential scope nor caller-owned snapshots share mutable state.
	tracker.Observe("different-auth", trendResult(900, 200))
	s.Scopes[0].BaselineMs = 999
	for _, v := range tracker.Snapshot().Scopes {
		if v.BaselineMs == 999 {
			t.Fatal("snapshot alias")
		}
	}
	if len(tracker.Snapshot().Scopes) != 2 {
		t.Fatal("scopes merged")
	}
}

func TestControlTrendInvalidAndUnhealthyWarmup(t *testing.T) {
	tracker := NewControlTrendTracker(model.ControlTrends{})
	for _, r := range []replayer.ExchangeResult{
		{StatusCode: 200}, {RequestSent: true, StatusCode: 200, ContextErr: context.Canceled},
		{RequestSent: true, StatusCode: 200, BodyTruncated: true}, trendResult(-1, 200), trendResult(1, 401),
	} {
		tracker.Observe("scope", r)
	}
	if s := tracker.Snapshot(); s.Ignored != 5 || len(s.Scopes) != 0 {
		t.Fatal(s)
	}
	for range trendWarmup {
		tracker.Observe("broken", trendResult(10, 500))
	}
	for range 20 {
		tracker.Observe("broken", trendResult(500, 500))
	}
	if s := tracker.Snapshot(); s.Scopes[0].Phase != "unavailable" || s.Signals != 0 {
		t.Fatal("failing warmup manufactured a baseline", s)
	}
	// Client timeouts count as errors; queue/caller cancellations above do not.
	for range trendWarmup {
		tracker.Observe("healthy", trendResult(10, 200))
	}
	for range 12 {
		r := trendResult(1000, 0)
		r.Err = errors.New("timeout")
		tracker.Observe("healthy", r)
	}
	if tracker.Snapshot().Signals != 1 {
		t.Fatal("transport error trend missing")
	}
}

func TestControlTrendOutlierAndConcurrentBounds(t *testing.T) {
	tracker := NewControlTrendTracker(model.ControlTrends{})
	for range trendWarmup {
		tracker.Observe("one", trendResult(100, 200))
	}
	tracker.Observe("one", trendResult(100000, 200))
	tracker.Observe("one", trendResult(100, 500))
	for range 15 {
		tracker.Observe("one", trendResult(100, 200))
	}
	if tracker.Snapshot().Signals != 0 {
		t.Fatal("isolated outlier became sustained degradation")
	}
	var wg sync.WaitGroup
	for i := 0; i < 160; i++ {
		wg.Go(func() {
			for range 15 {
				tracker.Observe(fmt.Sprint(i), trendResult(100, 200))
				_ = tracker.Snapshot()
			}
		})
	}
	wg.Wait()
	s := tracker.Snapshot()
	if len(s.Scopes) != maxTrendScopes || s.DroppedScopes == 0 {
		t.Fatal("unbounded scopes", len(s.Scopes))
	}
	restarted := NewControlTrendTracker(s).Snapshot()
	if restarted.Epoch != 2 || restarted.Observations != s.Observations || len(restarted.Scopes) != 0 {
		t.Fatal("stale baseline restored", restarted)
	}
}
