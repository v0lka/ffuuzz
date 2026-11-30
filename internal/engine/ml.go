package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"ffuuzz/internal/anomaly"
	"ffuuzz/internal/ml"
	"ffuuzz/internal/model"
	"ffuuzz/internal/replayer"
	"ffuuzz/internal/triage"
	"github.com/rs/zerolog"
)

var errMLControlBudget = errors.New("ML control request budget exhausted")

type mlRuntime struct {
	cfg                    model.MLConfig
	provider               ml.EmbeddingProvider
	age                    time.Duration
	gate                   chan struct{}
	cache                  map[string]*anomaly.MLBaseline
	order                  []string
	mu                     sync.Mutex
	stats                  model.MLExecutionStats
	controlBudgetExhausted bool
}

func newMLRuntime(c model.MLConfig, age time.Duration, p ml.EmbeddingProvider) *mlRuntime {
	resolved, err := model.ResolveMLConfig(c)
	if err != nil || !c.Enabled() {
		return nil
	}

	if age < time.Second {
		age = 15 * time.Minute
	}
	age = min(age, 300*time.Second)

	return &mlRuntime{
		cfg:      resolved,
		provider: p,
		age:      age,
		gate:     make(chan struct{}, 1),
		cache:    map[string]*anomaly.MLBaseline{},
		stats: model.MLExecutionStats{
			Enabled:         true,
			IsolationForest: model.MLDetectorStats{States: map[string]int64{}},
			Embeddings:      model.MLDetectorStats{States: map[string]int64{}},
		},
	}
}
func WithEmbeddings(p ml.EmbeddingProvider) EngineOption {
	return func(e *Engine) {
		e.embeddings = p
	}
}

// Actual transport admissions include controls, every prefix, redirect and retry.
func (r *mlRuntime) controlGate(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stats.ControlRequests >= int64(r.cfg.MaxControlRequests) {
		r.controlBudgetExhausted = true
		return errMLControlBudget
	}
	r.stats.ControlRequests++
	return nil
}

// A campaign shares one bounded cache and serial fit/inference admission.
func (r *mlRuntime) evaluate(ctx context.Context, control model.RecordingSession, index int, result replayer.ExchangeResult, base string, timeout time.Duration, rules []replayer.ExtractionRule, stop bool, controls controlReplayFactory) (model.MLScore, model.MLScore) {
	// An unprepared embedding model cannot justify extra requests to the target.
	if provider, ok := r.provider.(interface{ Prepared() bool }); ok && !r.cfg.IsolationForest.Enabled && !provider.Prepared() {
		// Identity is a status read for prepared-state providers. Preparation may
		// have completed since the hint, so only a current failure stops work.
		if _, err := r.provider.Identity(ctx); err != nil {
			code := "EMBEDDING_PROVIDER_UNAVAILABLE"
			var failure *ml.ProviderError
			if errors.As(err, &failure) {
				code = failure.Code
			}
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				code = "ML_TIMEOUT"
			}
			return r.failed("unavailable", code)
		}
	}
	// Nil and empty rules describe the same control policy after serialization.
	if len(rules) == 0 {
		rules = nil
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	select {
	case r.gate <- struct{}{}:
		defer func() {
			<-r.gate
		}()
	case <-ctx.Done():
		return r.failed("unavailable", "ML_TIMEOUT")
	}

	scope, err := anomaly.BaselineRequestKey(anomaly.BaselineScope{
		Session:         control,
		ExchangeIndex:   index,
		TargetURL:       base,
		TimeoutMs:       timeout.Milliseconds(),
		ExtractionRules: rules,
		StopRedirect:    stop,
		MaxAgeSeconds:   int(r.age / time.Second),
	})

	if err != nil {
		return r.failed("unsupported", "ML_SCOPE_INVALID")
	}

	keyBytes, _ := json.Marshal(struct {
		Scope  string
		Config model.MLConfig
	}{scope, r.cfg})
	sum := sha256.Sum256(keyBytes)
	key := hex.EncodeToString(sum[:])

	b := r.cache[key]

	if b != nil && time.Now().Before(b.Isolation.ExpiresAt) {
		r.mu.Lock()
		r.stats.CacheHits++
		r.mu.Unlock()
	} else {
		at := time.Now().UTC()
		count := 3
		if r.cfg.IsolationForest.Enabled {
			count = r.cfg.IsolationForest.TrainingSamples
		}

		// Missing embeddings configuration cannot generate pointless target probes.
		if !r.cfg.IsolationForest.Enabled && r.provider == nil {
			b = anomaly.FitMLBaseline(ctx, nil, r.cfg, scope, at, r.age, nil)
		} else {
			if controls == nil {
				return r.failed("unavailable", "ML_CONTROL_UNAVAILABLE")
			}
			samples, e := triage.CollectMLControls(ctx, control, index, base, timeout, rules, stop, controls(r.controlGate), zerolog.Nop(), count)
			// A failed collection cannot trigger inference on its partial reservoir.
			if e != nil {
				model.ReleaseExchangeResults(samples)
				samples = nil
			}
			b = anomaly.FitMLBaseline(ctx, samples, r.cfg, scope, at, r.age, r.provider)
			// Fitted baselines retain numbers and vectors, not replay response leases.
			model.ReleaseExchangeResults(samples)

			if e != nil {
				state, code := "unavailable", "ML_CONTROLS_UNAVAILABLE"
				r.mu.Lock()
				exhausted := r.controlBudgetExhausted
				r.mu.Unlock()
				// Replay may erase error wrapping, so retain an explicit rejection flag.
				if exhausted || errors.Is(e, errMLControlBudget) {
					state, code = "budget_exhausted", "ML_CONTROL_BUDGET"
				}
				if errors.Is(e, triage.ErrMLInput) {
					state, code = "unsupported", "ML_CONTROL_INPUT"
				}
				if errors.Is(e, triage.ErrMLControlBytes) {
					state, code = "budget_exhausted", "ML_CONTROL_RESPONSE_BUDGET"
				}
				for _, s := range []*model.MLScore{&b.Isolation, &b.Embedding} {
					if s.State != "disabled" {
						s.State = state
						s.ReasonCode = code
						s.Score = nil
					}
				}
			}
		}

		r.mu.Lock()
		r.stats.Fits++
		r.mu.Unlock()

		if b.Isolation.State != "ready" && b.Embedding.State != "ready" {
			b.Isolation.ExpiresAt = minTime(b.Isolation.ExpiresAt, at.Add(5*time.Second))
			b.Embedding.ExpiresAt = b.Isolation.ExpiresAt
		}

		if _, ok := r.cache[key]; !ok {
			if len(r.order) >= 32 {
				delete(r.cache, r.order[0])
				r.order = r.order[1:]
			}
			r.order = append(r.order, key)
		}
		r.cache[key] = b
	}

	i, e := b.Score(ctx, result, r.provider)
	r.observe(i, e)
	return i, e
}
func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
func (r *mlRuntime) failed(state, code string) (model.MLScore, model.MLScore) {
	b := anomaly.FitMLBaseline(context.Background(), nil, r.cfg, "", time.Now().UTC(), r.age, nil)

	i, e := b.Isolation, b.Embedding
	for _, s := range []*model.MLScore{&i, &e} {
		if s.State != "disabled" {
			s.State = state
			s.ReasonCode = code
		}
	}
	r.observe(i, e)
	return i, e
}
func (r *mlRuntime) observe(i, e model.MLScore) {
	r.mu.Lock()
	defer r.mu.Unlock()

	for j, s := range []model.MLScore{i, e} {
		stats := &r.stats.IsolationForest
		if j == 1 {
			stats = &r.stats.Embeddings
		}
		stats.States[s.State]++
		stats.LastState = s.State
		stats.LastReasonCode = s.ReasonCode
		if s.State == "ready" && s.Score != nil {
			stats.Evaluated++
			if *s.Score > s.Threshold {
				stats.Anomalies++
			}
		}
	}
}
func (r *mlRuntime) snapshot() model.MLExecutionStats {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.stats

	out.IsolationForest.States = cloneMLStates(r.stats.IsolationForest.States)
	out.Embeddings.States = cloneMLStates(r.stats.Embeddings.States)
	return out
}
func cloneMLStates(m map[string]int64) map[string]int64 {
	out := make(map[string]int64, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// Numeric scores create advisory-only hits; generic confirmation never sees them.
func mlHits(result replayer.ExchangeResult, scores ...model.MLScore) []anomaly.AnomalyHit {
	var hits []anomaly.AnomalyHit

	for _, s := range scores {
		if s.State != "ready" || s.Score == nil || *s.Score <= s.Threshold {
			continue
		}
		typ := model.FindingIsolationForest
		if s.Detector == "embeddings" {
			typ = model.FindingEmbedding
		}
		score := s

		hits = append(hits, anomaly.AnomalyHit{
			Type:       typ,
			Method:     result.Exchange.Request.Method,
			Endpoint:   result.Exchange.Request.Path,
			Exchange:   result.Exchange,
			ResultBody: result.RespBody,
			Details: model.FindingDetails{
				ML:         &score,
				RuleID:     s.AlgorithmVersion + ":" + s.ScopeSHA256,
				HTTPStatus: result.StatusCode,
				ObservedMs: result.DurationMs,
				TimeoutMs:  result.TimeoutMs,
			},
		})
	}
	return hits
}
