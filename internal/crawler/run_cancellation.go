package crawler

// Notification cancels execution before any status read or write can block.
func (s *Service) CancelRun(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if cancel := s.starting[id]; cancel != nil {
		cancel()
	}
	if active := s.active[id]; active != nil {
		active.cancel()
	}
}
