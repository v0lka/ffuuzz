package engine

import (
	"context"
	"time"

	"ffuuzz/internal/anomaly"
	"ffuuzz/internal/model"
)

type BaselineWriter interface {
	Save(context.Context, model.BaselineSnapshot) error
}

type EngineOption func(*Engine)

func WithBaselineRepository(repository BaselineWriter) EngineOption {
	return func(engine *Engine) { engine.baselineSnapshots = repository }
}

// Persist after processing hits, without changing the controls or any triage
// input. Storage failure is observable and does not turn history into evidence.
func (w *caseVerifier) persistBaseline(ctx context.Context, control model.RecordingSession, idx int, baseline *anomaly.BaselineEntry, measuredAt time.Time) {
	if ctx.Err() != nil {
		return
	}
	scope := anomaly.BaselineScope{Session: control, ExchangeIndex: idx, TargetURL: w.baseURL, TimeoutMs: w.reqTimeoutMs, StopRedirect: w.anomalyCfg.DetectRedirects, ExtractionRules: w.extractionRules, IgnoreJSONPaths: w.anomalyCfg.DiffIgnoreJSONPaths}
	snapshot, err := anomaly.BuildBaselineSnapshot(w.campaignID, scope, baseline, measuredAt, w.baselineMaxAge)
	if err == nil {
		storeCtx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		err = w.baselineSnapshots.Save(storeCtx, snapshot)
	}
	if err != nil {
		w.logger.Warn().Err(err).Str("recording_id", control.ID).Msg("baseline snapshot not persisted")
	}
}
