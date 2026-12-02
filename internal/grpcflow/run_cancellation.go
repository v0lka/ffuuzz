package grpcflow

import "ffuuzz/internal/model"

// Native campaign IDs already identify one immutable run.
func (s *Service) CancelRun(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if cancel := s.jobs[id]; cancel != nil {
		cancel(model.ErrRunUserStopped)
	}
}
