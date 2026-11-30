package engine

import (
	"context"
	"encoding/json"
	"time"

	"ffuuzz/internal/anomaly"
	"ffuuzz/internal/model"
	"ffuuzz/internal/triage"
)

func (w *findingVerifier) minimizeControlled(ctx context.Context, session model.RecordingSession, hit anomaly.AnomalyHit) (model.RecordingSession, anomaly.AnomalyHit, *model.MinimizationRecord) {
	if hit.ControlSession == nil {
		return session, hit, nil
	}
	// Keeping both original replay inputs adds evidence to the artifact. Bound
	// those snapshots before searching, leaving space for the reduced inputs,
	// mutation trace and confirmation samples within the artifact reader limit.
	inputBytes, err := json.MarshalIndent(struct{ Candidate, Control model.RecordingSession }{session, *hit.ControlSession}, "", "  ")
	if err != nil || len(inputBytes) > 2<<20 {
		w.logger.Debug().Msg("controlled minimization skipped for oversized evidence")
		return session, hit, nil
	}
	result, err := w.triager.MinimizeControlled(ctx, triage.ControlledCheck{
		FormalCheck:  triage.FormalCheck{Sequence: hit.SequenceCriterion, Candidate: session, Control: *hit.ControlSession, ExchangeIndex: hit.HitExchangeIndex, Type: hit.Type, RuleID: hit.Details.RuleID, Config: w.anomalyCfg, BaseURL: w.baseURL, Runs: w.triageCfg.ConfirmRuns, Timeout: time.Duration(w.reqTimeoutMs) * time.Millisecond, ExtractionRules: w.extractionRules},
		TimeoutPhase: hit.Details.TimeoutPhase, HTTPStatus: hit.Details.HTTPStatus,
	}, triage.MinimizeOptions{}, w.replayer, w.logger)
	if err != nil {
		w.logger.Warn().Msg("controlled minimization incomplete; retaining original artifact")
	}
	if result == nil {
		return session, hit, nil
	}
	record := &model.MinimizationRecord{Info: result.Info, OriginalSession: session, OriginalControlSession: *hit.ControlSession, OriginalMatchedExchangeIndex: hit.HitExchangeIndex}
	record.OriginalSequenceCriterion = hit.SequenceCriterion
	record.OriginalSession.EntryCount = len(record.OriginalSession.Entries)
	record.OriginalControlSession.EntryCount = len(record.OriginalControlSession.Entries)
	if !result.Info.Changed {
		return session, hit, record
	}
	artifactHit := hit
	artifactHit.SequenceCriterion = result.Check.Sequence
	artifactHit.HitExchangeIndex = result.Check.ExchangeIndex
	artifactHit.Details.ExchangeIndex = result.Check.ExchangeIndex
	artifactHit.Exchange = result.Check.Candidate.Entries[result.Check.ExchangeIndex]
	artifactHit.ControlSession = &result.Check.Control
	artifactHit.Details.Minimization = result.Info
	if result.Info.TimeoutEvidence != nil {
		artifactHit.Details.TimeoutEvidence = result.Info.TimeoutEvidence
	}
	if result.Info.ServerErrorEvidence != nil {
		artifactHit.Details.ServerErrorEvidence = result.Info.ServerErrorEvidence
	}
	if result.Info.FormalEvidence != nil {
		artifactHit.Details.FormalEvidence = result.Info.FormalEvidence
	}
	artifactHit.OpsByExchange = nil
	for _, index := range result.Info.KeptOriginalIndices {
		var ops []string
		if index < len(hit.OpsByExchange) {
			ops = append([]string(nil), hit.OpsByExchange[index]...)
		}
		artifactHit.OpsByExchange = append(artifactHit.OpsByExchange, ops)
	}
	return result.Check.Candidate, artifactHit, record
}
