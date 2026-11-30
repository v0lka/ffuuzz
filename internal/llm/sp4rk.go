// Package llm supplies bounded, evidence-aware workflows over sp4rk's LLM transport.
package llm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"

	spark "github.com/v0lka/sp4rk/llm"

	"ffuuzz/internal/config"
	"ffuuzz/internal/model"
)

// Each profile owns a fixed router. No shared active-model switch or metadata
// discovery participates in an accepted operation.
type sp4rkClient struct {
	router         *spark.Router
	model          string
	responseFormat string
	contextTokens  int
	prepare        func(context.Context) error
}

func (p *sp4rkClient) ModelIdentity() string { return "openai/" + p.model }

func newPreparedSp4rkClient(cfg config.LLMConfig, prepare func(context.Context) error, wrap func(http.RoundTripper) http.RoundTripper, transport *http.Transport) (*sp4rkClient, error) {
	client := providerHTTPClientWithTransport(cfg.Timeout, transport)
	if wrap != nil {
		client.Transport = wrap(client.Transport)
	}
	client.Transport = sdkContractTransport{
		base: client.Transport, endpoint: strings.TrimRight(cfg.BaseURL, "/") + "/chat/completions",
	}
	router, err := spark.NewRouter(context.Background(), spark.RouterConfig{
		Providers: []spark.ProviderEntry{{Name: "openai", ProviderType: "openai",
			APIKey: cfg.APIKey, BaseURL: cfg.BaseURL, Models: []string{cfg.Model}}},
		HTTPClient: client, MaxRetries: -1,
		// SDK diagnostics must never print model text, tool arguments or credentials.
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}, nil) // No registry: local inference must not probe remote model metadata.
	if err != nil {
		return nil, errors.New("cannot initialize sp4rk llm transport")
	}
	return &sp4rkClient{router: router, model: cfg.Model, responseFormat: cfg.ResponseFormat, contextTokens: cfg.ContextTokens, prepare: prepare}, nil
}

func (p *sp4rkClient) chat(ctx context.Context, input chatRequest) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	schema := input.outputSchema
	if input.analysis {
		schema = json.RawMessage(analysisSchema)
	}
	final := sdkFinalText{}
	policy := sdkCallPolicy{final: &final}
	if len(schema) > 0 {
		format := map[string]any{"type": p.responseFormat}
		if p.responseFormat == "json_schema" {
			format["json_schema"] = map[string]any{"name": "ffuuzz_output", "strict": true, "schema": schema}
		}
		var err error
		policy.responseFormat, err = json.Marshal(format)
		if err != nil {
			return "", errors.New("invalid llm output schema")
		}
	}
	messages := []spark.Message{{Role: "system", Content: input.system}, {Role: "user", Content: input.prompt}}
	counter := spark.NewSimpleTokenCounter()
	inputEstimate := counter.CountMessages(messages) + counter.Count(string(policy.responseFormat))
	if !fitsContext(inputEstimate, input.maxTokens, p.contextTokens) {
		return "", &model.LLMError{Code: "LLM_INPUT_TOO_LARGE"}
	}
	if p.prepare != nil {
		if err := p.prepare(ctx); err != nil {
			return "", err
		}
	}
	ctx = context.WithValue(ctx, sdkCallPolicyKey{}, policy)
	temperature := 0.1
	resp, err := p.router.Call(ctx, spark.ChatRequest{
		Model: p.model, Protocol: spark.ProtocolChatCompletions,
		Messages:  messages,
		MaxTokens: input.maxTokens, Temperature: &temperature,
	})
	if err != nil {
		if final.failure != nil {
			return "", providerError(ctx, final.failure)
		}
		return "", providerError(ctx, err)
	}
	if resp == nil || !final.received || resp.Model != p.model || resp.StopReason != "end_turn" || resp.Message.Role != "assistant" || len(resp.Message.ToolCalls) > 0 {
		return "", errors.New("sp4rk did not return a complete text response")
	}
	// Local parsers see the original final text, before SDK whitespace cleanup.
	// No reasoning field is copied into this per-call result.
	content := final.content
	// Preserve only the two observed final JSON headers in prompt-only mode.
	// Reasoning channels and trailing control tokens are never repaired.
	if p.responseFormat == "text" && len(schema) > 0 {
		for _, prefix := range []string{"<|channel|>final <|constrain|>json<|message|>", "<|channel|>final <|constrain|>JSON<|message|>"} {
			if strings.HasPrefix(content, prefix) {
				content = strings.TrimPrefix(content, prefix)
				break
			}
		}
	}
	return content, nil
}
