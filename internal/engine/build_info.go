package engine

import "ffuuzz/internal/model"

// The composition root supplies binary provenance once; each run owns a frozen copy.
func WithBuildInfo(info *model.BuildInfo) EngineOption {
	return func(e *Engine) { e.build = model.CopyBuildInfo(info) }
}
