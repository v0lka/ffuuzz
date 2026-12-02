package grpcflow

import (
	"context"
	"errors"
	"time"

	"ffuuzz/internal/completion"
	"ffuuzz/internal/model"
)

// Completion belongs to the admitted job, never to the caller or replay context.
// At most four retained jobs can retry; no target requests are repeated here.
func (s *Service) complete(kind, id, parent, status string, created time.Time, value any) error {
	row, err := historyObject(kind, id, parent, status, created, value)
	if err != nil {
		if s.OnError != nil {
			s.OnError(err)
		}
		return err
	}
	return completion.Retry(s.completionCtx, func(ctx context.Context) error {
		err := s.history.Save(ctx, row)
		// ErrStorageLimit denotes a proven application quota; physical outages remain retryable.
		if errors.Is(err, model.ErrGRPCIdentityConflict) || errors.Is(err, model.ErrStorageLimit) || errors.Is(err, model.ErrGRPCNotFound) {
			if s.OnError != nil {
				s.OnError(err)
			}
			return completion.Permanent(err)
		}
		return err
	}, s.OnError)
}
