package operations

import (
	"context"
	"ffuuzz/internal/model"
)

// RecordingKindInput is an explicit user decision, never inferred from credentials.
type RecordingKindInput struct {
	Kind model.RecordingKind `json:"kind" binding:"required"`
}

type recordingClassifier interface {
	SetKind(context.Context, string, model.RecordingKind) (*model.RecordingSession, error)
}

func (s *RecordingService) ClassifyRecording(ctx context.Context, id string, input RecordingKindInput) (*model.RecordingSession, error) {
	id, err := NormalizeID(id)
	if err != nil {
		return nil, err
	}
	if input.Kind != model.RecordingIndependent && input.Kind != model.RecordingScenario {
		return nil, Fail("INVALID_RECORDING_KIND", "kind must be independent or scenario", KindInvalid)
	}
	store, ok := s.cfg.Recordings.(recordingClassifier)
	if !ok {
		return nil, Fail("UNAVAILABLE", "recording classification unavailable", KindUnavailable)
	}
	session, err := store.SetKind(ctx, id, input.Kind)
	if err != nil {
		return nil, storageError(err, "CLASSIFICATION_FAILED")
	}
	if session == nil {
		return nil, Fail("NOT_FOUND", "recording not found", KindNotFound)
	}
	return session, nil
}
