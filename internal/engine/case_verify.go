package engine

import (
	"context"
	"time"

	"github.com/rs/zerolog"

	"ffuuzz/internal/anomaly"
	"ffuuzz/internal/endpoint"
	"ffuuzz/internal/model"
	"ffuuzz/internal/stateful"
	"ffuuzz/internal/triage"
)

// Detection owns baseline collection and emits hits through a narrow capability.
type findingHandler interface {
	handleHit(context.Context, anomaly.AnomalyHit, model.RecordingSession, []model.ExchangeResult, string, int64, []string) error
}

// Each detector pass can emit hits without owning their publication dependencies.
type caseVerifier struct {
	campaignID        string
	baseURL           string
	detector          anomaly.Detector
	triager           *triage.Triager
	replayer          SessionExecutor
	controlReplay     controlReplayFactory
	anomalyCfg        model.AnomalyConfig
	recordedStatuses  map[string]int
	baselineSnapshots BaselineWriter
	baselineMaxAge    time.Duration
	ml                *mlRuntime
	reqTimeoutMs      int64
	extractionRules   []model.ResponseExtractionRule
	hits              findingHandler
	logger            zerolog.Logger
}

// Verification binds each detector hit to its original occurrence and clean control.
func (w *caseVerifier) inspectCase(ctx context.Context, candidate *preparedCase, observed caseObservation) bool {
	// Check each result for anomalies. We attribute hits to the exchange
	// index that produced them and override hit.Method/hit.Endpoint with the
	// pre-mutation request so analysts see the original endpoint, not a
	// mutated path that may have been corrupted by URI fuzzing.
	for idx, result := range observed.results {
		if !w.inspectExchange(ctx, candidate, observed, idx, result) {
			return false
		}
	}
	return true
}

// One exchange owns its live controls until publication and baseline statistics finish.
func (w *caseVerifier) inspectExchange(ctx context.Context, candidate *preparedCase, observed caseObservation, idx int, result model.ExchangeResult) bool {
	// Sequence causality compares the same recorded occurrence at different indices.
	var sequenceCriterion *model.SequenceCriterion
	controlIndex := idx
	if candidate.sequence != nil {
		proof := *candidate.sequence
		proof.Order = append([]int(nil), candidate.sequence.Order...)
		proof.ControlIndex = proof.Order[idx]
		if candidate.control == nil {
			return true
		}
		var proofErr error
		controlIndex, proofErr = stateful.ValidateSequencePair(candidate.control.Entries, candidate.session.Entries, idx, &proof)
		if proofErr != nil {
			return true
		}
		sequenceCriterion = &proof
	}
	key := endpoint.KeyFromExchange(result.Exchange)
	if idx < len(candidate.originals) {
		key = endpoint.KeyFromExchange(candidate.originals[idx])
	}
	// Recorded status is advisory; it cannot act as a live comparison sample.
	var baseline *anomaly.BaselineEntry
	if status, ok := w.recordedStatuses[key.String()]; ok {
		baseline = &anomaly.BaselineEntry{StatusCode: status}
	}
	var liveControl *model.RecordingSession
	defer func() {
		if liveControl != nil && baseline != nil {
			model.ReleaseExchangeResults(baseline.Controls)
		}
	}()
	var baselineMeasuredAt time.Time
	if anomaly.NeedsLiveBaseline(w.anomalyCfg) {
		baseline = nil
		if idx < len(candidate.originals) && (len(candidate.operators[idx]) > 0 || sequenceCriterion != nil) {
			control := candidate.session
			control.Entries = append([]model.Exchange(nil), candidate.session.Entries...)
			control.Entries[idx] = model.CloneExchange(candidate.originals[idx])
			if sequenceCriterion != nil {
				control = *candidate.control
			}
			liveControl = &control
			var baselineErr error
			// Observe only the restored target in these existing fresh controls.
			// The wrapper returns the same results and adds no HTTP requests.
			healthReplay := controlHealthReplayer{rep: w.replayer, index: controlIndex}
			baseline, baselineErr = w.triager.CollectFormalBaseline(ctx, control, controlIndex, w.baseURL, candidate.timeout, w.extractionRules, w.anomalyCfg.DetectRedirects, healthReplay, w.logger)
			baselineMeasuredAt = time.Now().UTC()
			if baselineErr != nil {
				w.logger.Debug().Err(baselineErr).Msg("live formal baseline unavailable")
			}
			if ctx.Err() != nil {
				return false
			}
		}
	}

	hits := w.detector.Detect(result.Exchange, result, baseline, w.anomalyCfg)
	if w.ml != nil {
		if candidate.sequence != nil {
			w.ml.failed("unsupported", "SEQUENCE_CONTEXT")
		} else if idx < len(candidate.originals) && len(candidate.operators[idx]) > 0 {
			i, e := w.ml.evaluate(ctx, candidate.mlControl, idx, result, w.baseURL, candidate.timeout, w.extractionRules, w.anomalyCfg.DetectRedirects, w.controlReplay)
			hits = append(hits, mlHits(result, i, e)...)
		}
	}
	for _, hit := range hits {
		if anomaly.IsFormalType(hit.Type) && liveControl == nil {
			continue
		}
		hit.HitExchangeIndex = idx
		hit.SequenceCriterion = sequenceCriterion
		hit.OpsByExchange = candidate.operators
		hit.MutationTrace = candidate.trace
		// Deduplication owns generated input; evidence keeps the actual sent request.
		hit.RequestBeforeReplay = result.RequestBeforeReplay
		hit.SignatureExtractionRules = w.extractionRules
		if idx < len(candidate.session.Entries) {
			if hit.RequestBeforeReplay == nil {
				generated := candidate.session.Entries[idx].Request
				hit.RequestBeforeReplay = &generated
			}
			hit.SignaturePrefix = candidate.session.Entries[:idx]
		}
		hit.Details.ExchangeIndex = idx
		if anomaly.IsFormalType(hit.Type) {
			hit.ControlSession = liveControl
		}
		if anomaly.IsMLType(hit.Type) {
			hit.ControlSession = &candidate.mlControl
		}
		if idx < len(candidate.originals) {
			hit.OriginalRequest = candidate.originals[idx].Request
			hit.Method = candidate.originals[idx].Request.Method
			hit.Endpoint = candidate.originals[idx].Request.Path
			if hit.Type == model.FindingTimeout || hit.Type == model.FindingServerError {
				// Keep the candidate's preparation steps, restoring only this
				// request (including its cookie replay policy) for the control.
				control := candidate.session
				control.Entries = append([]model.Exchange(nil), candidate.session.Entries...)
				control.Entries[idx] = model.CloneExchange(candidate.originals[idx])
				if sequenceCriterion != nil {
					control = *candidate.control
				}
				hit.ControlSession = &control
			}
		}

		// hitOps = sequence ops (campaign-level) + this exchange's ops.
		// Sequence ops are session-wide so they always appear; per-
		// exchange ops vary across the session.
		hitOps := make([]string, 0, len(candidate.sequenceOps)+len(candidate.operators[idx]))
		hitOps = append(hitOps, candidate.sequenceOps...)
		hitOps = append(hitOps, candidate.operators[idx]...)

		if err := w.hits.handleHit(ctx, hit, candidate.session, observed.results, key.Path, candidate.task.MutationSeed, hitOps); err != nil {
			return false
		}
	}
	if liveControl != nil && w.baselineSnapshots != nil {
		w.persistBaseline(ctx, *liveControl, controlIndex, baseline, baselineMeasuredAt)
	}
	return true
}
