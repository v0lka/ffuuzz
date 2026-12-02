package operations

import (
	"context"
	"errors"

	"ffuuzz/internal/model"
)

// Finding commands own lookup and reproduction admission.
func (s *FindingService) Finding(ctx context.Context, id string) (*model.Finding, error) {
	id, err := NormalizeID(id)
	if err != nil {
		return nil, err
	}
	if s.cfg.Findings == nil {
		return nil, Fail("UNAVAILABLE", "finding storage unavailable", KindUnavailable)
	}
	f, err := s.cfg.Findings.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if f == nil {
		return nil, Fail("NOT_FOUND", "finding not found", KindNotFound)
	}
	return f, nil
}

func (s *FindingService) Reproduce(ctx context.Context, id string, runs int) (string, error) {
	if runs < 1 || runs > 20 {
		return "", Fail("INVALID_RUNS", "runs must be between 1 and 20", KindUnprocessable)
	}
	// Runtime admission and storage must use the same canonical finding key.
	id, err := NormalizeID(id)
	if err != nil {
		return "", err
	}
	ctx, finish, err := s.coordinator.Control(ctx, "finding", id)
	if err != nil {
		return "", err
	}
	defer finish()
	f, err := s.Finding(ctx, id)
	if err != nil {
		return "", err
	}
	if s.cfg.MLPaused && isMLFinding(f.Type) {
		return "", mlPausedError()
	}
	if f.ReproduceStatus == string(model.ReproduceRunning) || f.ReproduceStatus == string(model.ReproduceEnqueued) {
		return "", Fail("ALREADY_QUEUED", "reproduction is already queued or running", KindConflict)
	}
	// Storage atomically rotates the attempt identity and rejects an occupied slot.
	_, err = s.cfg.Findings.EnqueueReproduce(ctx, id, runs)
	if errors.Is(err, model.ErrReproductionConflict) {
		return "", Fail("ALREADY_QUEUED", "reproduction is already queued or running", KindConflict)
	}
	return id, err
}
