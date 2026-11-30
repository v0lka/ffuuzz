// Package llm provides LLM provider implementations for AI-assisted triage.
package llm

import (
	"context"
	"github.com/rs/zerolog"
	"net/http"

	"ffuuzz/internal/config"
	"ffuuzz/internal/triage"
)

// llmResponseJSON is the bounded analysis contract for the local model.
type llmResponseJSON struct {
	Classification string  `json:"classification"`
	Severity       string  `json:"severity"`
	Confidence     float64 `json:"confidence"`
	Exploitability string  `json:"exploitability"`
	Remediation    string  `json:"remediation"`
	Description    string  `json:"description"`
}

// NewProvider creates an LLM provider based on configuration.
// Returns (nil, nil) when cfg.Enabled is false — meaning LLM is gracefully disabled.
// Returns an error when cfg.Enabled is true but required fields are missing.
func NewProvider(cfg config.LLMConfig, _ zerolog.Logger) (triage.LLMProvider, error) {
	return newProvider(cfg, zerolog.Nop(), nil, nil, nil)
}

func newProvider(cfg config.LLMConfig, _ zerolog.Logger, prepare func(context.Context) error, wrap func(http.RoundTripper) http.RoundTripper, transport *http.Transport) (triage.LLMProvider, error) {
	if !cfg.Enabled {
		return nil, nil
	}
	if cfg.Mode == "managed" && prepare == nil {
		return nil, ErrBackendUnavailable
	}

	var err error
	cfg, err = cfg.Resolve()
	if err != nil {
		return nil, err
	}

	client, err := newPreparedSp4rkClient(cfg, prepare, wrap, transport)
	if err != nil {
		return nil, err
	}
	return &provider{chatClient: client, maxTokens: cfg.MaxTokens, timeout: cfg.Timeout}, nil
}
