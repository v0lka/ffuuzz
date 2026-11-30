package llm

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"ffuuzz/internal/config"
)

// Exact counting is opt-in and confined to the reviewed llama.cpp protocol.
// No request, count, rendered template or provider-private text is cached.
type agentContextPreflight struct {
	base                    http.RoundTripper
	endpoint, props, models string
	model                   string
	contextTokens           int
}

type agentContextMeasurement struct {
	inputTokens int
	binding     [32]byte
}

const (
	maxContextMetadataBytes = 256 << 10
	llamaContextCommit      = "620d2225cc436ab0b001e3200e590e3b286ef9ab"
)

var errContextPreflightUnavailable = &agentResponseError{"MODEL_UNAVAILABLE", "Local model context preflight is unavailable"}

func newAgentContextPreflight(cfg config.LLMConfig, base http.RoundTripper) *agentContextPreflight {
	endpoint := strings.TrimRight(cfg.BaseURL, "/")
	// llama.cpp's api_prefix precedes both /v1 and /props. Retain that
	// prefix, scheme and authority instead of choosing a second endpoint.
	root := strings.TrimSuffix(endpoint, "/v1")
	return &agentContextPreflight{base: base, endpoint: endpoint + "/chat/completions/input_tokens", props: root + "/props", models: endpoint + "/models", model: cfg.Model, contextTokens: cfg.ContextTokens}
}

func (p *agentContextPreflight) count(wire *http.Request, data []byte) (agentContextMeasurement, error) {
	var empty agentContextMeasurement
	if err := wire.Context().Err(); err != nil {
		return empty, err
	}
	if len(data) > maxSDKRequestBytes {
		return empty, ErrContextLimit
	}
	before, err := p.binding(wire)
	if err != nil {
		return empty, err
	}
	value, err := p.read(wire, http.MethodPost, p.endpoint, data, 2048)
	if err != nil {
		return empty, err
	}
	object, ok := value.(map[string]any)
	if !ok || len(object) != 2 || object["object"] != "response.input_tokens" {
		return empty, errContextPreflightUnavailable
	}
	count, ok := contextMetadataInt(object["input_tokens"], 1_000_000_000)
	if !ok {
		return empty, errContextPreflightUnavailable
	}
	// Detect observable changes during counting; this is not an atomic model
	// reload lease or a weight digest. The server must remain the same loaded
	// single-model instance through the following generation exchange.
	after, err := p.binding(wire)
	if err != nil {
		return empty, err
	}
	if before != after {
		return empty, errContextPreflightUnavailable
	}
	return agentContextMeasurement{inputTokens: count, binding: after}, nil
}

func (p *agentContextPreflight) binding(wire *http.Request) ([32]byte, error) {
	var empty [32]byte
	value, err := p.read(wire, http.MethodGet, p.props, nil, maxContextMetadataBytes)
	if err != nil {
		return empty, err
	}
	props, ok := value.(map[string]any)
	if !ok {
		return empty, errContextPreflightUnavailable
	}
	build, ok := props["build_info"].(string)
	commit := strings.TrimPrefix(build, "b11669-")
	if !ok || commit == build || len(commit) < 8 || !strings.HasPrefix(llamaContextCommit, commit) {
		return empty, errContextPreflightUnavailable
	}
	primary, ok := props["model_alias"].(string)
	if !ok || primary == "" || props["is_sleeping"] != false {
		return empty, errContextPreflightUnavailable
	}
	settings, ok := props["default_generation_settings"].(map[string]any)
	loaded, valid := contextMetadataInt(settings["n_ctx"], 2_000_000)
	if !ok || !valid || loaded != p.contextTokens {
		return empty, errContextPreflightUnavailable
	}
	if _, ok := contextMetadataInt(props["total_slots"], 1024); !ok {
		return empty, errContextPreflightUnavailable
	}
	modalities, ok := props["modalities"].(map[string]any)
	if !ok || modalities["vision"] != false || modalities["audio"] != false || modalities["video"] != false {
		return empty, errContextPreflightUnavailable
	}
	// All prompt-affecting metadata exposed by this build joins the fence.
	bound := map[string]any{"build_info": build, "model_alias": primary, "n_ctx": loaded, "total_slots": props["total_slots"]}
	for _, name := range []string{"model_path", "chat_template", "bos_token", "eos_token"} {
		value, ok := props[name].(string)
		if !ok || (name == "chat_template" && value == "") {
			return empty, errContextPreflightUnavailable
		}
		bound[name] = value
	}
	if tools, exists := props["chat_template_tool_use"]; exists {
		if _, ok := tools.(string); !ok {
			return empty, errContextPreflightUnavailable
		}
		bound["chat_template_tool_use"] = tools
	}
	value, err = p.read(wire, http.MethodGet, p.models, nil, maxContextMetadataBytes)
	if err != nil {
		return empty, err
	}
	models, ok := value.(map[string]any)
	entries, list := models["data"].([]any)
	if !ok || !list || len(entries) != 1 {
		return empty, errContextPreflightUnavailable
	}
	model, ok := entries[0].(map[string]any)
	if !ok || model["id"] != primary || model["owned_by"] != "llamacpp" {
		return empty, errContextPreflightUnavailable
	}
	meta, ok := model["meta"].(map[string]any)
	modelContext, valid := contextMetadataInt(meta["n_ctx"], 2_000_000)
	if !ok || !valid || modelContext != loaded {
		return empty, errContextPreflightUnavailable
	}
	aliases, ok := model["aliases"].([]any)
	if !ok || len(aliases) > 64 {
		return empty, errContextPreflightUnavailable
	}
	matched := primary == p.model
	for _, alias := range aliases {
		name, ok := alias.(string)
		if !ok || !validAgentText(name, 256) {
			return empty, errContextPreflightUnavailable
		}
		matched = matched || name == p.model
	}
	if !matched {
		return empty, errContextPreflightUnavailable
	}
	bound["model_meta"], bound["aliases"] = meta, aliases
	encoded, _ := json.Marshal(bound)
	return sha256.Sum256(encoded), nil
}

func contextMetadataInt(value any, max int64) (int, bool) {
	number, ok := value.(json.Number)
	if !ok {
		return 0, false
	}
	n, err := number.Int64()
	return int(n), err == nil && n > 0 && n <= max
}

func (p *agentContextPreflight) read(wire *http.Request, method, endpoint string, data []byte, limit int) (any, error) {
	if err := wire.Context().Err(); err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(wire.Context(), method, endpoint, bytes.NewReader(data))
	if err != nil {
		return nil, errContextPreflightUnavailable
	}
	request.Header = wire.Header.Clone()
	request.Header.Del("Content-Length")
	request.Header.Del("OpenAI-Organization")
	request.Header.Del("OpenAI-Project")
	request.Header.Set("Content-Type", "application/json")
	request.GetBody = nil
	response, err := p.base.RoundTrip(request)
	if err != nil {
		return nil, contextPreflightError(wire.Context(), err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK || response.ContentLength > int64(limit) {
		return nil, errContextPreflightUnavailable
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, int64(limit)+1))
	if err != nil {
		return nil, contextPreflightError(wire.Context(), err)
	}
	value, err := agentJSON(body, limit, 16, 16384)
	if err != nil {
		return nil, errContextPreflightUnavailable
	}
	return value, nil
}

func contextPreflightError(ctx context.Context, err error) error {
	err = providerError(ctx, err)
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	var categorized interface{ ModelFailureCode() string }
	if errors.As(err, &categorized) && categorized.ModelFailureCode() != "MODEL_REQUEST_REJECTED" {
		return err
	}
	return errContextPreflightUnavailable
}
