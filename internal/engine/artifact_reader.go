package engine

import "context"

// Verification is an injected capability; callers cannot request arbitrary file paths.
type VerifiedArtifactReader func(context.Context, string, int64, string) ([]byte, error)

func WithVerifiedArtifactReader(read VerifiedArtifactReader) EngineOption {
	return func(e *Engine) { e.artifactReader = read }
}
