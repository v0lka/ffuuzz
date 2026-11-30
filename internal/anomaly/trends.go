package anomaly

import (
	"crypto/sha256"
	"encoding/hex"
	"math"
	"sort"
	"sync"

	"ffuuzz/internal/model"
)

const trendWarmup = 12
const trendAlpha = 0.2
const maxTrendScopes = 128

type controlSeries struct {
	view                                           model.ControlTrend
	healthy                                        int
	errors                                         int
	m2                                             float64
	latencyHigh, latencyLow, errorsHigh, errorsLow int
}

// ControlTrendTracker observes restored controls only, with bounded per-scope memory.
type ControlTrendTracker struct {
	mu     sync.Mutex
	stats  model.ControlTrends
	series map[string]*controlSeries
}

// Restart keeps aggregate history but requires fresh warmup after process restart.
func NewControlTrendTracker(previous model.ControlTrends) *ControlTrendTracker {
	previous.Enabled, previous.Method = true, "ewma"
	previous.Alpha, previous.Warmup = trendAlpha, trendWarmup
	previous.Epoch++
	previous.Scopes = nil
	return &ControlTrendTracker{stats: previous, series: make(map[string]*controlSeries)}
}

// Observe does not send requests or change rate limits, severity or finding status.
func (t *ControlTrendTracker) Observe(scope string, r model.ExchangeResult) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if scope == "" || !r.RequestSent || r.ContextErr != nil || r.BodyTruncated || r.DurationMs < 0 ||
		(r.Err == nil && (r.StatusCode < 200 || r.StatusCode >= 400 && r.StatusCode < 500)) {
		t.stats.Ignored++
		return
	}
	// Bound even untrusted scope strings before retaining a key.
	digest := sha256.Sum256([]byte(scope))
	key := hex.EncodeToString(digest[:])
	s := t.series[key]
	if s == nil {
		if len(t.series) >= maxTrendScopes {
			t.stats.DroppedScopes++
			return
		}
		s = &controlSeries{view: model.ControlTrend{Scope: key, Phase: "warming"}}
		t.series[key] = s
	}
	t.stats.Observations++
	failed := r.Err != nil || r.StatusCode >= 500
	// Recovery starts a fresh warmup, never a baseline trained on failed controls.
	if s.view.Phase == "unavailable" && !failed {
		s = &controlSeries{view: model.ControlTrend{Scope: key, Phase: "warming"}}
		t.series[key] = s
	}
	s.view.Samples++
	if s.view.Samples <= trendWarmup {
		if failed {
			s.errors++
		} else {
			s.healthy++
			x := float64(r.DurationMs)
			delta := x - s.view.BaselineMs
			s.view.BaselineMs += delta / float64(s.healthy)
			s.m2 += delta * (x - s.view.BaselineMs)
		}
		if s.view.Samples == trendWarmup {
			s.view.Phase = "unavailable"
			// A failing startup is not a healthy baseline for later comparisons.
			if s.healthy >= 10 {
				s.view.Phase = "monitoring"
				s.view.BaselineStddev = math.Sqrt(max(0, s.m2/float64(s.healthy-1)))
				s.view.BaselineErrors = float64(s.errors) / trendWarmup
				s.view.LatencyEWMA, s.view.ErrorEWMA = s.view.BaselineMs, s.view.BaselineErrors
				// NIST EWMA asymptotic 3-sigma limit, with practical noise floors.
				s.view.LatencyLimit = s.view.BaselineMs + max(20, max(.2*s.view.BaselineMs, 3*s.view.BaselineStddev*math.Sqrt(trendAlpha/(2-trendAlpha))))
				p := max(1.0/trendWarmup, s.view.BaselineErrors)
				s.view.ErrorLimit = max(.2, p+3*math.Sqrt(p*(1-p)*trendAlpha/(2-trendAlpha)))
			}
		}
		return
	}
	if s.view.Phase != "monitoring" {
		return
	}
	value := 0.0
	if failed {
		value = 1
	}
	s.view.ErrorEWMA = trendAlpha*value + (1-trendAlpha)*s.view.ErrorEWMA
	t.transition(&s.view.ErrorsActive, &s.errorsHigh, &s.errorsLow, s.view.ErrorEWMA > s.view.ErrorLimit)
	// Failed/incomplete measurements cannot masquerade as latency observations.
	if !failed {
		s.view.LatencyEWMA = trendAlpha*float64(r.DurationMs) + (1-trendAlpha)*s.view.LatencyEWMA
		t.transition(&s.view.LatencyActive, &s.latencyHigh, &s.latencyLow, s.view.LatencyEWMA > s.view.LatencyLimit && float64(r.DurationMs) > s.view.LatencyLimit)
	}
}

// Debounce both activation and recovery; a single outlier is not a sustained trend.
func (t *ControlTrendTracker) transition(active *bool, high, low *int, exceeded bool) {
	if exceeded {
		*high = min(3, *high+1)
		*low = 0
	} else {
		*low = min(3, *low+1)
		*high = 0
	}
	if !*active && *high == 3 {
		*active = true
		t.stats.Signals++
	}
	if *active && *low == 3 {
		*active = false
		t.stats.Recoveries++
	}
}

// Snapshot owns its slices and provides deterministic, privacy-safe persistence.
func (t *ControlTrendTracker) Snapshot() model.ControlTrends {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := t.stats
	out.Scopes = make([]model.ControlTrend, 0, len(t.series))
	for _, s := range t.series {
		out.Scopes = append(out.Scopes, s.view)
	}
	sort.Slice(out.Scopes, func(i, j int) bool { return out.Scopes[i].Scope < out.Scopes[j].Scope })
	return out
}
