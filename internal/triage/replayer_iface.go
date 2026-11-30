package triage

import (
	"context"
	"time"

	"ffuuzz/internal/model"
)

// SessionReplayer guarantees fresh cookies and variables for each observation.
// The transport owns clients and worker state; triage supplies data and a budget.
type SessionReplayer interface {
	ReplayIsolatedSession(context.Context, model.RecordingSession, string, time.Duration, []model.ResponseExtractionRule) ([]model.ExchangeResult, error)
}
