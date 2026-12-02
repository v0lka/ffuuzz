package config

import (
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// Profile definitions refer to an environment secret, never an inline API key.
type LLMBackendConfig struct {
	ID     string
	Config LLMConfig
}

type llmBackendInput struct {
	Mode             string `json:"mode"`
	ManagedModel     string `json:"managed_model"`
	ID               string `json:"id"`
	Enabled          bool   `json:"enabled"`
	Provider         string `json:"provider"`
	Model            string `json:"model"`
	BaseURL          string `json:"base_url"`
	APIKeyEnv        string `json:"api_key_env"`
	ResponseFormat   string `json:"response_format"`
	MaxTokens        int    `json:"max_tokens"`
	ContextTokens    int    `json:"context_tokens"`
	ContextPreflight string `json:"context_preflight"`
	Timeout          string `json:"timeout"`
}

var backendIDPattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)
var backendSecretPattern = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,127}$`)

// Bound configuration before decoding; malformed profiles stop startup safely.
func ParseLLMBackends(raw string, lookup func(string) (string, bool)) ([]LLMBackendConfig, error) {
	invalid := errors.New("invalid FFUUZZ_LLM_BACKENDS: use at most 8 distinct named profiles with valid LLM settings and environment key references")
	if raw == "" {
		return nil, nil
	}
	if len(raw) > 64<<10 || !utf8.ValidString(raw) {
		return nil, invalid
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	var inputs []json.RawMessage
	if dec.Decode(&inputs) != nil || len(inputs) > 8 || inputs == nil {
		return nil, invalid
	}
	var extra any
	if dec.Decode(&extra) != io.EOF {
		return nil, invalid
	}
	seen := map[string]bool{"default": true}
	out := make([]LLMBackendConfig, 0, len(inputs))
	for _, encoded := range inputs {
		input, err := decodeLLMBackendInput(encoded)
		if err != nil {
			return nil, invalid
		}
		if !backendIDPattern.MatchString(input.ID) || seen[input.ID] {
			return nil, invalid
		}
		seen[input.ID] = true
		cfg := LLMConfig{Mode: input.Mode, ManagedModel: input.ManagedModel, Enabled: input.Enabled, Provider: input.Provider, Model: input.Model,
			BaseURL: input.BaseURL, ResponseFormat: input.ResponseFormat, MaxTokens: input.MaxTokens, ContextTokens: input.ContextTokens, ContextPreflight: input.ContextPreflight}
		if input.Timeout != "" {
			var err error
			cfg.Timeout, err = time.ParseDuration(input.Timeout)
			if err != nil {
				return nil, invalid
			}
		}
		if input.APIKeyEnv != "" {
			if !backendSecretPattern.MatchString(input.APIKeyEnv) || lookup == nil {
				return nil, invalid
			}
			cfg.APIKey, _ = lookup(input.APIKeyEnv)
		}
		// Local profiles validate even when disabled; authentication is optional.
		resolved, err := cfg.Resolve()
		if err != nil {
			return nil, invalid
		}
		resolved.APIKey, resolved.Enabled = cfg.APIKey, cfg.Enabled
		out = append(out, LLMBackendConfig{ID: input.ID, Config: resolved})
	}
	return out, nil
}

// Reject duplicate, differently cased, unknown and null fields before resolution.
func decodeLLMBackendInput(raw json.RawMessage) (llmBackendInput, error) {
	var input llmBackendInput
	invalid := errors.New("invalid LLM backend object")
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	if token, err := dec.Token(); err != nil || token != json.Delim('{') {
		return input, invalid
	}
	seen := map[string]bool{}
	for dec.More() {
		token, err := dec.Token()
		key, ok := token.(string)
		if err != nil || !ok || seen[key] {
			return input, invalid
		}
		switch key {
		case "mode", "managed_model", "id", "enabled", "provider", "model", "base_url", "api_key_env", "response_format", "max_tokens", "context_tokens", "context_preflight", "timeout":
		default:
			return input, invalid
		}
		seen[key] = true
		var value json.RawMessage
		if dec.Decode(&value) != nil || string(value) == "null" {
			return input, invalid
		}
	}
	if _, err := dec.Token(); err != nil {
		return input, invalid
	}
	if json.Unmarshal(raw, &input) != nil {
		return input, invalid
	}
	if seen["context_tokens"] && input.ContextTokens == 0 {
		return input, invalid
	}
	return input, nil
}
