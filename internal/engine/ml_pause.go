package engine

// WithMLPaused disables campaign and reproduction admission without deleting history.
func WithMLPaused(paused bool) EngineOption {
	return func(e *Engine) { e.mlPaused = paused }
}
