package engine

import "ffuuzz/internal/model"

// A late retry can cancel only the matching immutable run, never its successor.
func (e *Engine) CancelRun(campaignID, runID string) {
	e.mu.Lock()
	active := e.running[campaignID]
	if active != nil && active.runID() == runID {
		active.cancel(model.ErrRunUserStopped)
	}
	e.mu.Unlock()
}
