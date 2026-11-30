package engine

import (
	"context"
	"encoding/base64"

	"github.com/rs/zerolog"

	"ffuuzz/internal/anomaly"
	"ffuuzz/internal/model"
	"ffuuzz/internal/stateful"
)

// caseObservation carries replay output without changing the prepared request trace.
type caseObservation struct {
	results []model.ExchangeResult
	err     error
	failed  bool
}

// Observation can replay and report feedback, but has no persistence capabilities.
type caseObserver struct {
	replayer        SessionExecutor
	baseURL         string
	extractionRules []model.ResponseExtractionRule
	feedback        *caseFeedback
	logger          zerolog.Logger
}

// Replay and observation never perform finding or artifact persistence.
func (w *caseObserver) observeCase(ctx context.Context, candidate *preparedCase) caseObservation {
	results, err := w.replayer.ReplayIsolatedSession(ctx, candidate.session, w.baseURL, candidate.timeout, w.extractionRules)
	observeExploration(ctx, candidate, results, err)
	failed := w.recordApplications(candidate, results, err)
	if err != nil {
		w.logger.Debug().Err(err).Str("recording_id", candidate.task.Session.ID).Msg("replay session error")
		return caseObservation{results: results, err: err, failed: failed}
	}
	w.feedback.recordResponses(candidate, results)
	return caseObservation{results: results, failed: failed}
}

// Coverage needs a complete response and fresh dependency state on this replay.
func observeExploration(ctx context.Context, candidate *preparedCase, results []model.ExchangeResult, replayErr error) {
	// Coverage needs a complete final response and a healthy path on this fresh replay.
	if candidate.probe != nil {
		observations := make([]stateful.Observation, len(results))
		observedState, _ := stateful.NewRuntime(candidate.control.Entries)
		for i, r := range results {
			step := ""
			if r.Exchange.ReplayState != nil {
				step = r.Exchange.ReplayState.Step
			}
			complete := replayErr == nil && ctx.Err() == nil && anomaly.CompleteResponse(r) && r.TimeoutMs == candidate.timeout.Milliseconds()
			response := model.ResponseData{Status: r.StatusCode, Headers: r.RespHeaders, BodyTruncated: !complete || len(r.RespBody) > stateful.MaxBodyBytes}
			if !response.BodyTruncated {
				response.BodyB64 = base64.StdEncoding.EncodeToString(r.RespBody)
			}
			produced := false
			if observedState != nil {
				observedState.Capture(step, response)
				produced = observedState.ProducerReady(step)
			}
			observations[i] = stateful.Observation{Step: step, Complete: complete, Produced: produced, Status: r.StatusCode}
		}
		candidate.probe.Observe(observations)
	}
}

// Generated operators receive credit only when their request was actually sent.
func (w *caseObserver) recordApplications(candidate *preparedCase, results []model.ExchangeResult, replayErr error) bool {
	// Generation alone is not an operator application. Count only probes that
	// were written; preparation exchanges and unreached mutations add no credit.
	var sentOps []string
	anySent := false
	sequenceSent := false
	failed := replayErr != nil || len(results) != len(candidate.session.Entries)
	for i, result := range results {
		if result.Err != nil || !result.RequestSent {
			failed = true
		}
		if result.RequestSent {
			// Attribute reordered steps to their original endpoint; preparation stays unmutated.
			original := result.Exchange
			if i < len(candidate.originals) {
				original = candidate.originals[i]
			}
			mutated := i < len(candidate.operators) && len(candidate.operators[i]) > 0
			if candidate.sequence != nil && i < len(candidate.sequence.Order) {
				original = candidate.task.Session.Entries[candidate.sequence.Order[i]]
				mutated = stateful.SequenceTargetChanged(candidate.sequence.Order, i)
			}
			if visual := w.feedback.execution.visual(); visual != nil {
				visual.exchange(original, result, mutated)
			}
			anySent = true
			if candidate.sequence != nil && stateful.SequenceTargetChanged(candidate.sequence.Order, i) && (candidate.sequence.StateTransition == nil || i == len(candidate.sequence.Order)-1) {
				sequenceSent = true
			}
			if i < len(candidate.operators) {
				sentOps = append(sentOps, candidate.operators[i]...)
			}
		}
	}
	if sequenceSent || candidate.sequence == nil && anySent {
		sentOps = append(sentOps, candidate.sequenceOps...)
	}
	if w.feedback.intensity != nil {
		w.feedback.intensity.RecordApplication(sentOps)
	}
	return failed
}
