package triage

import (
	"context"
	"time"

	"ffuuzz/internal/anomaly"
	"ffuuzz/internal/model"
)

// Optional observation preserves the SessionReplayer contract for other consumers.
type controlObserver interface {
	ObserveControlResult(string, model.ExchangeResult)
}

func observeRestoredControl(ctx context.Context, rep SessionReplayer, session model.RecordingSession, index int, base string, budget time.Duration, rules []model.ResponseExtractionRule, stopRedirect bool, result model.ExchangeResult) {
	observer, ok := rep.(controlObserver)
	if !ok || ctx.Err() != nil || !result.RequestSent || result.ContextErr != nil || result.TimeoutMs != budget.Milliseconds() || index < 0 || index >= len(session.Entries) || !sameSequenceOccurrence(result.Exchange, session.Entries[index], session.Entries[index].ReplayState != nil && session.Entries[index].ReplayState.Step != "") {
		return
	}
	stopRedirect = stopRedirect || session.Entries[index].ReplayState != nil && session.Entries[index].ReplayState.StopRedirect
	scope, err := anomaly.BaselineRequestKey(anomaly.BaselineScope{Session: session, ExchangeIndex: index, TargetURL: base, TimeoutMs: budget.Milliseconds(), StopRedirect: stopRedirect, ExtractionRules: rules})
	if err == nil {
		observer.ObserveControlResult(scope, result)
	}
}
