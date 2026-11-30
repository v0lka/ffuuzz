package engine

import (
	"context"
	"errors"
	"testing"

	"ffuuzz/internal/anomaly"
	"ffuuzz/internal/model"
	"ffuuzz/internal/triage"
	"github.com/rs/zerolog"
)

type observationFailureStore struct {
	*mockFindingStore
	cause error
}

func (s observationFailureStore) ObserveRunFinding(context.Context, string, string, string) error {
	return s.cause
}

// A duplicate publication must still surface a failed run-history acknowledgement.
func TestDuplicateObservationFailureNotifiesCampaign(t *testing.T) {
	cause := errors.New("observation unavailable")
	store := observationFailureStore{mockFindingStore: &mockFindingStore{createFn: func(context.Context, model.Finding) error { return model.ErrDuplicateFinding }}, cause: cause}
	notified := 0
	w := NewWorker(WorkerConfig{CampaignID: "campaign", RunID: "run", Findings: store, Triager: triage.NewTriager(), Logger: zerolog.Nop(), OnPersistenceError: func(err error) {
		if !errors.Is(err, cause) {
			t.Error(err)
		}
		notified++
	}})
	err := w.processorForTest().handleHit(context.Background(), anomaly.AnomalyHit{Type: model.FindingRegexMatch}, model.RecordingSession{}, nil, "/", 1, nil)
	if !errors.Is(err, cause) || notified != 1 {
		t.Fatal(err, notified)
	}
}
