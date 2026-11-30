package cli

import (
	"ffuuzz/internal/app"
	"github.com/rs/zerolog"
)

// Lifecycle diagnostics use stderr's existing logger, without private close errors.
func shutdownProgressLogger(logger zerolog.Logger) func(app.ShutdownProgress) {
	return func(progress app.ShutdownProgress) {
		level := zerolog.InfoLevel
		if progress.Extended && progress.Phase != "complete" {
			level = zerolog.WarnLevel
		}
		logger.WithLevel(level).Str("component", "runtime").Str("stage", "shutdown").
			Str("phase", progress.Phase).Int64("elapsed_ms", progress.Elapsed.Milliseconds()).
			Bool("extended_drain", progress.Extended).Msg("application shutdown progress")
	}
}
