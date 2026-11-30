package engine

import (
	"context"
	"crypto/sha256"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"ffuuzz/internal/anomaly"
	"ffuuzz/internal/model"
	"ffuuzz/internal/replayer"
)

const (
	adaptiveMaxPause    = 30 * time.Second
	adaptiveCooldown    = time.Second
	adaptiveRecovery    = 5 * time.Second
	adaptiveMaxControls = 128
)

type controlTiming struct {
	reference             time.Duration
	warmup                int
	samples, slow, failed int
	lastUsed              uint64
}

// adaptiveRate changes scheduling only. Candidate 5xx, latency and timeouts
// remain detector inputs, never evidence of general target overload here.
// Each campaign has bounded timing history and retains no HTTP payloads.
type adaptiveRate struct {
	mu                  sync.Mutex
	limiter             *Limiter
	stats               model.AdaptiveRateStats
	floor               float64
	lastBad, lastChange time.Time
	healthy             int
	sequence            uint64
	controls            map[[32]byte]*controlTiming
}

func newAdaptiveRate(l *Limiter, ceiling float64, previous model.AdaptiveRateStats) *adaptiveRate {
	ceiling = max(1, ceiling)
	a := &adaptiveRate{limiter: l, floor: max(1, ceiling/16), controls: make(map[[32]byte]*controlTiming)}
	a.stats = model.AdaptiveRateStats{Enabled: true, CeilingRPS: ceiling, CurrentRPS: ceiling,
		Reductions: previous.Reductions, Recoveries: previous.Recoveries, ControlSamples: previous.ControlSamples, OverloadSignals: previous.OverloadSignals}
	// Scheduling state can survive cache eviction/restart without converting
	// historical response measurements into fresh controls. Clamp stored values
	// to today's limits and cap clock skew / untrusted future pauses.
	now := time.Now()
	var pause time.Time
	if previous.Enabled {
		if previous.CurrentRPS > 0 && !math.IsNaN(previous.CurrentRPS) && !math.IsInf(previous.CurrentRPS, 0) {
			a.stats.CurrentRPS = max(a.floor, min(ceiling, previous.CurrentRPS))
		}
		if until, err := time.Parse(time.RFC3339Nano, previous.PauseUntil); err == nil && until.After(now) {
			pause = now.Add(min(adaptiveMaxPause, until.Sub(now)))
			a.stats.PauseUntil = pause.UTC().Format(time.RFC3339Nano)
		}
		if a.stats.CurrentRPS < ceiling || !pause.IsZero() {
			a.lastBad, a.lastChange = now, now
		}
	}
	l.SetRate(a.stats.CurrentRPS, pause)
	return a
}

func (a *adaptiveRate) idleRetention() time.Duration {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.stats.CurrentRPS < a.stats.CeilingRPS {
		return adaptiveMaxPause
	}
	return 0
}

// Configuration changes cannot reset an overload reduction or Retry-After pause.
func (a *adaptiveRate) setCeiling(ceiling float64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	ceiling = max(1, ceiling)
	backoff := a.stats.CurrentRPS < a.stats.CeilingRPS || !a.lastBad.IsZero() && time.Since(a.lastBad) < adaptiveRecovery
	if backoff {
		a.stats.CurrentRPS = min(a.stats.CurrentRPS, ceiling)
	} else {
		a.stats.CurrentRPS = ceiling
	}
	a.stats.CeilingRPS = ceiling
	a.floor = min(a.stats.CurrentRPS, max(1, ceiling/16))
	a.limiter.SetRate(a.stats.CurrentRPS, time.Time{})
}

func (a *adaptiveRate) snapshot() model.AdaptiveRateStats {
	a.mu.Lock()
	defer a.mu.Unlock()
	s := a.stats
	if until, err := time.Parse(time.RFC3339Nano, s.PauseUntil); err == nil && !until.After(time.Now()) {
		s.PauseUntil = ""
	}
	return s
}

// Only 429 and 503 carrying a valid Retry-After are explicit backpressure.
// A 429 without that header still gets a short, bounded pause. Invalid or huge
// header values cannot overflow durations or stall a campaign indefinitely.
func retryDelay(value string, now time.Time) (time.Duration, bool) {
	value = strings.TrimSpace(value)
	if value == "" || len(value) > 128 {
		return 0, false
	}
	digits := true
	for _, c := range value {
		if c < '0' || c > '9' {
			digits = false
			break
		}
	}
	if digits {
		n, err := strconv.ParseUint(value, 10, 64)
		if err != nil || n >= uint64(adaptiveMaxPause/time.Second) {
			return adaptiveMaxPause, true
		}
		return time.Duration(n) * time.Second, true
	}
	when, err := http.ParseTime(value)
	if err != nil {
		return 0, false
	}
	return min(adaptiveMaxPause, max(0, when.Sub(now))), true
}

func (a *adaptiveRate) observeResult(r replayer.ExchangeResult) {
	if !r.RequestSent || r.ContextErr != nil {
		return
	}
	now := time.Now()
	delay, retry := retryDelay(r.RespHeaders.Get("Retry-After"), now)
	a.mu.Lock()
	defer a.mu.Unlock()
	if r.StatusCode == http.StatusTooManyRequests || r.StatusCode == http.StatusServiceUnavailable && retry {
		if !retry {
			delay = time.Second
		}
		reason := "http_429"
		if r.StatusCode == http.StatusServiceUnavailable {
			reason = "http_503_retry_after"
		}
		a.reduceLocked(now, delay, reason)
		return
	}
	if r.Err == nil && !r.BodyTruncated && r.StatusCode >= 200 && r.StatusCode < 400 {
		a.healthy = min(8, a.healthy+1)
		a.recoverLocked(now)
	} else {
		a.healthy = 0
	}
}

func (a *adaptiveRate) reduceLocked(now time.Time, delay time.Duration, reason string) {
	a.stats.OverloadSignals++
	a.lastBad = now
	a.healthy = 0
	// Many concurrent responses can report the same overload episode. Apply
	// at most one multiplicative reduction per second, while honoring pauses.
	if a.lastChange.IsZero() || now.Sub(a.lastChange) >= adaptiveCooldown {
		next := max(a.floor, a.stats.CurrentRPS/2)
		if next < a.stats.CurrentRPS {
			a.stats.Reductions++
		}
		a.stats.CurrentRPS = next
		a.lastChange = now
	}
	until := now.Add(delay)
	if old, err := time.Parse(time.RFC3339Nano, a.stats.PauseUntil); err == nil && old.After(until) {
		until = old
	}
	if delay > 0 || until.After(now) {
		a.stats.PauseUntil = until.UTC().Format(time.RFC3339Nano)
	}
	a.stats.LastReason = reason
	a.limiter.SetRate(a.stats.CurrentRPS, until)
}

func (a *adaptiveRate) recoverLocked(now time.Time) {
	if a.stats.CurrentRPS >= a.stats.CeilingRPS || a.healthy < 8 || now.Sub(a.lastBad) < adaptiveRecovery || now.Sub(a.lastChange) < adaptiveRecovery {
		return
	}
	if until, err := time.Parse(time.RFC3339Nano, a.stats.PauseUntil); err == nil && until.After(now) {
		return
	}
	a.stats.CurrentRPS = min(a.stats.CeilingRPS, a.stats.CurrentRPS+a.stats.CeilingRPS/10)
	a.stats.Recoveries++
	a.lastChange = now
	a.healthy = 0
	a.limiter.SetRate(a.stats.CurrentRPS, time.Time{})
}

func (a *adaptiveRate) observeControl(scope string, r replayer.ExchangeResult) {
	if scope == "" || !r.RequestSent || r.ContextErr != nil {
		return
	}
	// Reuse baseline identity: restored request, auth, preparation, extraction,
	// redirects and active budget. Retain only a fixed-size digest in history.
	key := sha256.Sum256([]byte(scope))
	now := time.Now()
	a.mu.Lock()
	defer a.mu.Unlock()
	a.stats.ControlSamples++
	a.sequence++
	c := a.controls[key]
	if c == nil {
		if len(a.controls) >= adaptiveMaxControls {
			var oldest [32]byte
			seq := ^uint64(0)
			for k, v := range a.controls {
				if v.lastUsed < seq {
					oldest, seq = k, v.lastUsed
				}
			}
			delete(a.controls, oldest)
		}
		c = &controlTiming{}
		a.controls[key] = c
	}
	c.lastUsed = a.sequence
	healthy := r.Err == nil && !r.BodyTruncated && r.StatusCode >= 200 && r.StatusCode < 400
	duration := time.Duration(min(max(0, r.DurationMs), int64(time.Hour/time.Millisecond))) * time.Millisecond
	// A recorded endpoint may normally return an error or be slow. Learn
	// three successful fresh controls before considering relative degradation.
	if c.warmup < 3 {
		if healthy {
			c.reference += duration / 3
			c.warmup++
		}
		return
	}
	c.samples++
	slow := healthy && duration > max(c.reference*3, c.reference+200*time.Millisecond)
	if slow {
		c.slow++
	}
	if r.Err != nil || r.StatusCode >= 500 {
		c.failed++
	}
	if c.samples < 3 {
		return
	}
	switch {
	case c.slow >= 2:
		a.reduceLocked(now, 0, "control_latency")
	case c.failed >= 2:
		a.reduceLocked(now, 0, "control_failures")
	case healthy && !slow:
		// Healthy reference moves slowly; overloaded samples cannot teach
		// the controller to accept an increasing latency as normal.
		c.reference = (c.reference*7 + duration) / 8
	}
	c.samples, c.slow, c.failed = 0, 0, 0
}

// controlHealthReplayer observes the restored target of existing baseline
// replays. Preparation may contain other mutations, so it is not sampled.
// Results, extraction, cookies, cancellation and triage decisions pass through.
type controlHealthReplayer struct {
	rep   SessionExecutor
	index int
}

// Statistical observations include confirmation controls without changing adaptive pacing.
func (r controlHealthReplayer) ObserveControlResult(scope string, result replayer.ExchangeResult) {
	if observer, ok := r.rep.(interface {
		ObserveControlResult(string, model.ExchangeResult)
	}); ok {
		observer.ObserveControlResult(scope, result)
	}
}

func (r controlHealthReplayer) ReplayIsolatedSession(ctx context.Context, session model.RecordingSession, base string, budget time.Duration, rules []model.ResponseExtractionRule) ([]replayer.ExchangeResult, error) {
	results, err := r.rep.ReplayIsolatedSession(ctx, session, base, budget, rules)
	observer, observes := r.rep.(interface {
		ObserveControlCompletion(string, model.ExchangeResult)
	})
	if err == nil && ctx.Err() == nil && observes && r.index >= 0 && r.index < len(results) {
		stopRedirect := session.Entries[r.index].ReplayState != nil && session.Entries[r.index].ReplayState.StopRedirect
		scope, scopeErr := anomaly.BaselineRequestKey(anomaly.BaselineScope{Session: session, ExchangeIndex: r.index, TargetURL: base, TimeoutMs: results[r.index].TimeoutMs, StopRedirect: stopRedirect, ExtractionRules: rules})
		if scopeErr == nil {
			observer.ObserveControlCompletion(scope, results[r.index])
		}
	}
	return results, err
}
