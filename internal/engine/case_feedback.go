package engine

import (
	"fmt"

	"ffuuzz/internal/anomaly"
	"ffuuzz/internal/endpoint"
	"ffuuzz/internal/metrics"
	"ffuuzz/internal/model"
)

// Adaptive feedback owns observations, never mutation, replay or persistence.
type caseFeedback struct {
	execution *executionTracker
	intensity *IntensityTracker
	seeds     *SeedInterestTracker
	planner   *EndpointPlanner
}

// Artifact windows and novelty feedback use the same completed replay results.
func (w *caseFeedback) recordResponses(candidate *preparedCase, results []model.ExchangeResult) {
	// Update session entries with actual responses from replay (default 64KB
	// head truncation). For regex-match findings handleHit later replaces the
	// matching entry's response with a window centered on the match offset so
	// the matching substring is preserved in the artifact.
	for i, result := range results {
		if i < len(candidate.session.Entries) {
			candidate.session.Entries[i].Response = buildResponseData(result)
			candidate.session.Entries[i].DurationMs = result.DurationMs
		}
	}

	// Record responses for coverage-guided feedback tracking, and feed the
	// per-endpoint reward to the planner. The planner reward delta uses the
	// same novelty coefficients as the seed-level tracker so both signals
	// stay calibrated. Reward is attributed to the unmutated request's
	// endpoint key — this keeps URI-mutation noise out of the key derivation.
	if w.seeds != nil {
		for i, result := range results {
			// Partial/unsent responses cannot establish a new response structure.
			if !result.RequestSent || result.Err != nil || result.ContextErr != nil || result.BodyTruncated || i >= len(candidate.originals) {
				continue
			}
			k := endpoint.KeyFromExchange(candidate.originals[i])
			delta := w.seeds.RecordObservation(candidate.task.Session.ID, fmt.Sprint(k), result.StatusCode, result.RespBody)
			if w.planner != nil && delta > 0 {
				w.planner.Reward(k, delta)
			}
		}
	}
}

// Only accepted findings influence adaptive scheduling and public counters.
func (w *caseFeedback) recordFinding(hit anomaly.AnomalyHit, endpointPattern, sessionID string, ops []string) {
	// Record finding for adaptive intensity tracking
	if visual := w.execution.visual(); visual != nil {
		visual.finding(hit.Method, endpointPattern)
	}
	if w.intensity != nil {
		w.intensity.RecordFinding(ops)
	}

	// Record finding for coverage-guided feedback tracking
	if w.seeds != nil {
		w.seeds.RecordFinding(sessionID)
	}

	// Record finding for the endpoint planner. The planner uses this to
	// bias future Pick() decisions toward fruitful endpoints.
	if w.planner != nil {
		w.planner.RecordFinding(endpoint.NewKey(hit.Method, endpointPattern))
	}

	metrics.FindingsTotal.WithLabelValues(string(hit.Type), hit.Method, endpointPattern).Inc()
}
