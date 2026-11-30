package autopilot

import (
	"context"
	"errors"
	"sync/atomic"

	"ffuuzz/internal/autopilot/contract"
)

// Only a worker already counted in the service drain may issue late cleanup
// observations/settlements. This private capability never admits new effects.
type controlLease struct {
	service *TaskService
	active  atomic.Bool
}
type controlLeaseKey struct{}

func (s *TaskService) admittedControl(ctx context.Context) bool {
	lease, ok := ctx.Value(controlLeaseKey{}).(*controlLease)
	return ok && lease.service == s && lease.active.Load()
}

func (s *TaskService) beginObservation(ctx context.Context) (context.Context, func(), error) {
	if s.admittedControl(ctx) {
		if err := ctx.Err(); err != nil {
			return nil, nil, public(err)
		}
		return ctx, func() {}, nil
	}
	return s.begin(ctx)
}

func (s *TaskService) checkObservation(ctx context.Context) error {
	if !s.admittedControl(ctx) {
		return s.check(ctx)
	}
	if err := ctx.Err(); err != nil {
		return public(err)
	}
	if err := s.owner(ctx); err != nil {
		return public(errors.Join(contract.ErrOwnership, err))
	}
	return nil
}
