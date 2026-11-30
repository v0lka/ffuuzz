package config

import (
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// FieldError identifies an invalid setting without exposing its value.
type FieldError struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

func (e FieldError) Error() string { return e.Field + ": " + e.Message }

type setting struct {
	field, env string
	dest       any
}

// One catalog owns the startup field names, environment keys and destinations.
func settings(c *Config) []setting {
	return []setting{
		{"autopilot_enabled", "FFUUZZ_AUTOPILOT_ENABLED", &c.AutopilotEnabled},
		{"pause_ml_detectors", "FFUUZZ_PAUSE_ML_DETECTORS", &c.PauseMLDetectors},
		{"api_address", "FFUUZZ_API_ADDRESS", &c.APIAddress},
		{"proxy_address", "FFUUZZ_PROXY_ADDRESS", &c.ProxyAddress},
		{"database_uri", "FFUUZZ_DATABASE_URI", &c.DatabaseURI},
		{"artifact_dir", "FFUUZZ_ARTIFACT_DIR", &c.ArtifactDir},
		{"req_timeout", "FFUUZZ_REQ_TIMEOUT", &c.ReqTimeout},
		{"shutdown_timeout", "FFUUZZ_SHUTDOWN_TIMEOUT", &c.ShutdownTimeout},
		{"workers", "FFUUZZ_WORKERS", &c.Workers},
		{"rps", "FFUUZZ_RPS", &c.RPS},
		{"runtime.max_workers", "FFUUZZ_MAX_WORKERS", &c.Runtime.MaxWorkers},
		{"runtime.rps", "FFUUZZ_GLOBAL_RPS", &c.Runtime.RPS},
		{"max_body_bytes", "FFUUZZ_MAX_BODY_BYTES", &c.MaxBodyBytes},
		{"tls_skip_verify", "FFUUZZ_TLS_SKIP_VERIFY", &c.TLSSkipVerify},
		{"tls.min_version", "FFUUZZ_TLS_MIN_VERSION", &c.TLS.MinVersion},
		{"tls.handshake_timeout", "FFUUZZ_TLS_HANDSHAKE_TIMEOUT", &c.TLS.HandshakeTimeout},
		{"tls.disable_session_tickets", "FFUUZZ_TLS_DISABLE_SESSION_TICKETS", &c.TLS.DisableSessionTickets},
		{"cert_cache.max_entries", "FFUUZZ_CERT_CACHE_MAX_ENTRIES", &c.CertCache.MaxEntries},
		{"cert_cache.memory_only", "FFUUZZ_CERT_MEMORY_ONLY", &c.CertCache.MemoryOnly},
		{"cert_cache.cert_dir", "FFUUZZ_CERT_CACHE_DIR", &c.CertCache.CertDir},
		{"llm.enabled", "FFUUZZ_LLM_ENABLED", &c.LLM.Enabled},
		{"llm.mode", "FFUUZZ_LLM_MODE", &c.LLM.Mode},
		{"llm.managed_model", "FFUUZZ_LLM_MANAGED_MODEL", &c.LLM.ManagedModel},
		{"llm.provider", "FFUUZZ_LLM_PROVIDER", &c.LLM.Provider},
		{"llm.api_key", "FFUUZZ_LLM_API_KEY", &c.LLM.APIKey},
		{"llm.base_url", "FFUUZZ_LLM_BASE_URL", &c.LLM.BaseURL},
		{"llm.model", "FFUUZZ_LLM_MODEL", &c.LLM.Model},
		{"llm.response_format", "FFUUZZ_LLM_RESPONSE_FORMAT", &c.LLM.ResponseFormat},
		{"llm.max_tokens", "FFUUZZ_LLM_MAX_TOKENS", &c.LLM.MaxTokens},
		{"llm.context_tokens", "FFUUZZ_LLM_CONTEXT_TOKENS", &c.LLM.ContextTokens},
		{"llm.context_preflight", "FFUUZZ_LLM_CONTEXT_PREFLIGHT", &c.LLM.ContextPreflight},
		{"llm.timeout", "FFUUZZ_LLM_TIMEOUT", &c.LLM.Timeout},
	}
}

// SettingFields maps catalogued startup field paths to environment keys.
func SettingFields() map[string]string {
	fields := make(map[string]string)
	for _, s := range settings(&Config{}) {
		fields[s.field] = s.env
	}
	return fields
}

// SettingValues returns catalogued startup settings as environment strings.
// Callers must keep secret values private; this is not a JSON representation.
func (c *Config) SettingValues() map[string]string {
	values := make(map[string]string)
	for _, s := range settings(c) {
		switch p := s.dest.(type) {
		case *string:
			values[s.env] = *p
		case *int:
			values[s.env] = strconv.Itoa(*p)
		case *bool:
			values[s.env] = strconv.FormatBool(*p)
		case *time.Duration:
			values[s.env] = p.String()
		case *uint16:
			if *p == tls.VersionTLS13 {
				values[s.env] = "1.3"
			} else {
				values[s.env] = "1.2"
			}
		}
	}
	return values
}

// ParseSettings applies provided settings to defaults. Invalid fields retain
// their defaults; errors follow catalog order. Omitted fields are untouched.
func ParseSettings(values map[string]string) (*Config, []FieldError) {
	cfg := DefaultConfig()
	var errs []FieldError
	for _, s := range settings(cfg) {
		if value, ok := values[s.env]; ok {
			if err := s.apply(value); err != nil {
				errs = append(errs, FieldError{Field: s.field, Message: err.Error()})
			}
		}
	}
	return cfg, errs
}

func (s setting) apply(value string) error {
	if strings.ContainsAny(value, "\r\n\x00") {
		return errors.New("must not contain line breaks or NUL")
	}
	switch p := s.dest.(type) {
	case *string:
		if err := validateSettingString(s.field, value); err != nil {
			return err
		}
		// Clearing the dialect restores the local server's prompt-only default.
		if s.field == "llm.response_format" && value == "" {
			value = DefaultConfig().LLM.ResponseFormat
		}
		if s.field == "llm.context_preflight" && value == "" {
			value = DefaultConfig().LLM.ContextPreflight
		}
		*p = value
	case *bool:
		b, err := strconv.ParseBool(value)
		if err != nil {
			return errors.New("must be a boolean")
		}
		*p = b
	case *int:
		n, err := strconv.Atoi(value)
		minValue := 1
		if s.field == "cert_cache.max_entries" || s.field == "llm.max_tokens" {
			minValue = 0
		}
		if err != nil || n < minValue {
			return fmt.Errorf("must be an integer >= %d", minValue)
		}
		if s.field == "llm.max_tokens" && n > 32768 {
			return errors.New("must be between 0 (default) and 32768")
		}
		if s.field == "llm.context_tokens" && n > 2_000_000 {
			return errors.New("must be between 1 and 2000000")
		}
		if s.field == "runtime.max_workers" && n > 1024 {
			return errors.New("must be between 1 and 1024")
		}
		if s.field == "runtime.rps" && n > 100000 {
			return errors.New("must be between 1 and 100000")
		}
		*p = n
	case *time.Duration:
		// Empty optional nested values reset to startup defaults.
		if value == "" && (s.field == "tls.handshake_timeout" || s.field == "llm.timeout") {
			return nil
		}
		d, err := time.ParseDuration(value)
		if err != nil {
			return errors.New("must be a valid Go duration (e.g. 3s, 500ms, 1m)")
		}
		if d <= 0 {
			return errors.New("must be a positive duration")
		}
		if s.field == "llm.timeout" && (d < time.Millisecond || d > 10*time.Minute) {
			return errors.New("must be between 1ms and 10m")
		}
		*p = d
	case *uint16:
		switch value {
		case "":
			return nil
		case "1.2":
			*p = tls.VersionTLS12
		case "1.3":
			*p = tls.VersionTLS13
		default:
			return errors.New("must be \"1.2\" or \"1.3\"")
		}
	}
	return nil
}

func validateSettingString(field, value string) error {
	switch field {
	case "api_address", "proxy_address":
		_, port, err := net.SplitHostPort(value)
		n, parseErr := strconv.Atoi(port)
		if err != nil || parseErr != nil || n < 0 || n > 65535 {
			return errors.New("must contain a host and a numeric port between 0 and 65535")
		}
	case "artifact_dir", "cert_cache.cert_dir":
		if strings.TrimSpace(value) == "" {
			return errors.New("must not be empty")
		}
	case "llm.mode":
		if value != "" && value != "external" && value != "managed" {
			return errors.New("must be external or managed")
		}
	case "llm.managed_model":
		if value != "" && value != "qwen3.5-9b-q5_k_m" {
			return errors.New("choose a reviewed catalog model")
		}
	case "llm.response_format":
		if value != "" && value != "json_object" && value != "json_schema" && value != "text" {
			return errors.New("must be \"json_object\", \"json_schema\" or \"text\"")
		}
	case "llm.context_preflight":
		if value != "" && value != "estimate" && value != "llama_cpp" {
			return errors.New("must be \"estimate\" or \"llama_cpp\"")
		}
	case "llm.provider":
		switch strings.ToLower(strings.TrimSpace(value)) {
		case "", "openai":
		default:
			return errors.New("only servers using the openai-compatible protocol are supported")
		}
	case "llm.api_key":
		if len(value) > 8192 || strings.ContainsFunc(value, unicode.IsControl) {
			return errors.New("invalid llm API key")
		}
	case "llm.model":
		if len(value) > 256 || strings.ContainsFunc(value, unicode.IsSpace) || strings.ContainsFunc(value, unicode.IsControl) {
			return errors.New("llm model must be configured without whitespace")
		}
	case "llm.base_url":
		if value != "" {
			u, err := url.Parse(value)
			if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.ForceQuery || strings.Contains(value, "#") || u.Opaque != "" {
				return errors.New("llm base URL must be an absolute HTTP(S) URL without credentials, query or fragment")
			}
		}
	}
	return nil
}

// Resolve validates a complete provider configuration and fills legacy zero
// defaults. Partial settings updates use ParseSettings without requiring secrets.
func (c LLMConfig) Resolve() (LLMConfig, error) {
	cfg := DefaultConfig()
	if c.Mode == "" {
		c.Mode = "external"
	}
	if c.Mode == "managed" {
		if c.ManagedModel == "" {
			c.ManagedModel = "qwen3.5-9b-q5_k_m"
		}
		c.Model = c.ManagedModel
		c.MaxTokens, c.ContextTokens, c.Timeout, c.ContextPreflight = 2048, 16384, 90*time.Second, "llama_cpp"
	}
	if c.Timeout == 0 {
		c.Timeout = cfg.LLM.Timeout
	}
	if c.MaxTokens == 0 {
		c.MaxTokens = cfg.LLM.MaxTokens
	}
	if c.ContextTokens == 0 {
		c.ContextTokens = cfg.LLM.ContextTokens
	}
	if c.ContextPreflight == "" {
		c.ContextPreflight = cfg.LLM.ContextPreflight
	}
	if c.ResponseFormat == "" {
		c.ResponseFormat = cfg.LLM.ResponseFormat
	}
	c.Provider = strings.ToLower(strings.TrimSpace(c.Provider))
	// Keep the existing protocol identifier while making the local endpoint explicit.
	if c.Provider == "" {
		c.Provider = cfg.LLM.Provider
	}
	if c.BaseURL == "" {
		c.BaseURL = cfg.LLM.BaseURL
	}
	cfg.LLM = c
	parsed, errs := ParseSettings(cfg.SettingValues())
	if len(errs) > 0 {
		return c, errs[0]
	}
	if c.Provider == "" {
		return c, errors.New("llm provider must be configured")
	}
	if c.Model == "" {
		return c, errors.New("llm model must be explicitly configured without whitespace")
	}
	if c.ContextTokens <= c.MaxTokens {
		return c, errors.New("llm context tokens must exceed maximum output tokens")
	}
	return parsed.LLM, nil
}
