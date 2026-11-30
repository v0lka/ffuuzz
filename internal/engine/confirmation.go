package engine

import (
	"context"
	"time"

	"ffuuzz/internal/anomaly"
	"ffuuzz/internal/model"
	"ffuuzz/internal/triage"
)

// Candidate evidence must never suppress a later controlled confirmation.
func controlledSignaturePrefix(typ model.FindingType) string {
	switch {
	case typ == model.FindingTimeout:
		return "|timeout:v2|"
	case typ == model.FindingServerError:
		return "|server-error:v1|"
	case anomaly.IsFormalType(typ):
		return "|formal:v1|"
	default:
		return ""
	}
}

// Confirmation failures retain candidate evidence; cancellation stops persistence.
func (w *findingVerifier) confirmControlledHit(ctx context.Context, hit *anomaly.AnomalyHit, session model.RecordingSession) (bool, error) {
	if w.triageCfg.ConfirmRuns <= 0 || hit.ControlSession == nil {
		return false, nil
	}

	var confirmed bool
	var err error
	kind := "formal"
	timeout := time.Duration(w.reqTimeoutMs) * time.Millisecond
	switch hit.Type {
	case model.FindingTimeout:
		kind = "timeout"
		confirmed, hit.Details.TimeoutEvidence, err = w.triager.ConfirmTimeout(ctx, triage.TimeoutCheck{
			Sequence: hit.SequenceCriterion, Candidate: session, Control: *hit.ControlSession,
			ExchangeIndex: hit.HitExchangeIndex, Phase: hit.Details.TimeoutPhase,
			BaseURL: w.baseURL, Runs: w.triageCfg.ConfirmRuns, Timeout: timeout, ExtractionRules: w.extractionRules,
		}, w.replayer, w.logger)
	case model.FindingServerError:
		kind = "server-error"
		confirmed, hit.Details.ServerErrorEvidence, err = w.triager.ConfirmServerError(ctx, triage.ServerErrorCheck{
			Sequence: hit.SequenceCriterion, Candidate: session, Control: *hit.ControlSession,
			ExchangeIndex: hit.HitExchangeIndex, HTTPStatus: hit.Details.HTTPStatus,
			BaseURL: w.baseURL, Runs: w.triageCfg.ConfirmRuns, Timeout: timeout, ExtractionRules: w.extractionRules,
		}, w.replayer, w.logger)
	default:
		confirmed, hit.Details.FormalEvidence, err = w.triager.ConfirmFormal(ctx, triage.FormalCheck{
			Sequence: hit.SequenceCriterion, Candidate: session, Control: *hit.ControlSession,
			ExchangeIndex: hit.HitExchangeIndex, Type: hit.Type, RuleID: hit.Details.RuleID, Config: w.anomalyCfg,
			BaseURL: w.baseURL, Runs: w.triageCfg.ConfirmRuns, Timeout: timeout, ExtractionRules: w.extractionRules,
		}, w.replayer, w.logger)
	}
	if err != nil {
		w.logger.Warn().Err(err).Msg("controlled " + kind + " confirmation incomplete")
	}
	return confirmed, ctx.Err()
}
