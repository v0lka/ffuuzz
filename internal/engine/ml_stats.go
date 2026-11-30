package engine

func (t *executionTracker) setML(r *mlRuntime) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.mlSnapshot = r.snapshot
}
func (t *executionTracker) freezeML() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.mlSnapshot != nil {
		snapshot := t.mlSnapshot()
		t.stats.ML = &snapshot
		t.mlSnapshot = nil
	}
}
