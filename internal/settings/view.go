// Package settings owns the saved configuration editor independently of transports.
package settings

import (
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"sync"
	"time"

	"ffuuzz/internal/config"
	"ffuuzz/internal/model"
)

type TLSView struct {
	MinVersion            string `json:"min_version"`
	HandshakeTimeout      string `json:"handshake_timeout"`
	DisableSessionTickets bool   `json:"disable_session_tickets"`
}

type CertCacheView struct {
	MaxEntries int    `json:"max_entries"`
	MemoryOnly bool   `json:"memory_only"`
	CertDir    string `json:"cert_dir"`
}

// Process caps apply across campaigns; each campaign retains its own narrower limits.
type ProcessLimitsView struct {
	MaxWorkers int `json:"max_workers"`
	RPS        int `json:"rps"`
}

type LLMView struct {
	Mode             string `json:"mode"`
	ManagedModel     string `json:"managed_model"`
	Enabled          bool   `json:"enabled"`
	Provider         string `json:"provider"`
	APIKey           string `json:"api_key"`
	BaseURL          string `json:"base_url"`
	Model            string `json:"model"`
	MaxTokens        int    `json:"max_tokens"`
	ContextTokens    int    `json:"context_tokens"`
	ContextPreflight string `json:"context_preflight"`
	Timeout          string `json:"timeout"`
	ResponseFormat   string `json:"response_format"`
}

type View struct {
	Revision        string            `json:"revision"`
	APIAddress      string            `json:"api_address"`
	ProxyAddress    string            `json:"proxy_address"`
	DatabaseURI     string            `json:"database_uri"`
	ArtifactDir     string            `json:"artifact_dir"`
	ReqTimeout      string            `json:"req_timeout"`
	ShutdownTimeout string            `json:"shutdown_timeout"`
	Workers         int               `json:"workers"`
	RPS             int               `json:"rps"`
	Runtime         ProcessLimitsView `json:"runtime"`
	MaxBodyBytes    int               `json:"max_body_bytes"`
	TLSSkipVerify   bool              `json:"tls_skip_verify"`
	TLS             TLSView           `json:"tls"`
	CertCache       CertCacheView     `json:"cert_cache"`
	LLM             LLMView           `json:"llm"`
}

// Pointer fields preserve omission independently at every level of an update.
type TLSUpdate struct {
	MinVersion            *string `json:"min_version"`
	HandshakeTimeout      *string `json:"handshake_timeout"`
	DisableSessionTickets *bool   `json:"disable_session_tickets"`
}
type CertCacheUpdate struct {
	MaxEntries *int    `json:"max_entries"`
	MemoryOnly *bool   `json:"memory_only"`
	CertDir    *string `json:"cert_dir"`
}

type ProcessLimitsUpdate struct {
	MaxWorkers *int `json:"max_workers,omitempty"`
	RPS        *int `json:"rps,omitempty"`
}
type LLMUpdate struct {
	Mode             *string `json:"mode"`
	ManagedModel     *string `json:"managed_model"`
	Enabled          *bool   `json:"enabled"`
	Provider         *string `json:"provider"`
	APIKey           *string `json:"api_key"`
	BaseURL          *string `json:"base_url"`
	Model            *string `json:"model"`
	MaxTokens        *int    `json:"max_tokens"`
	ContextTokens    *int    `json:"context_tokens"`
	ContextPreflight *string `json:"context_preflight"`
	Timeout          *string `json:"timeout"`
	ResponseFormat   *string `json:"response_format"`
}

type Update struct {
	ExpectedRevision *string              `json:"expected_revision,omitempty"`
	APIAddress       *string              `json:"api_address,omitempty"`
	ProxyAddress     *string              `json:"proxy_address,omitempty"`
	DatabaseURI      *string              `json:"database_uri,omitempty"`
	ArtifactDir      *string              `json:"artifact_dir,omitempty"`
	ReqTimeout       *string              `json:"req_timeout,omitempty"`
	ShutdownTimeout  *string              `json:"shutdown_timeout,omitempty"`
	Workers          *int                 `json:"workers,omitempty"`
	RPS              *int                 `json:"rps,omitempty"`
	Runtime          *ProcessLimitsUpdate `json:"runtime,omitempty"`
	MaxBodyBytes     *int                 `json:"max_body_bytes,omitempty"`
	TLSSkipVerify    *bool                `json:"tls_skip_verify,omitempty"`
	TLS              *TLSUpdate           `json:"tls,omitempty"`
	CertCache        *CertCacheUpdate     `json:"cert_cache,omitempty"`
	LLM              *LLMUpdate           `json:"llm,omitempty"`
}

// Autopilot admission is an explicit process startup decision. Reject attempts
// to edit that switch instead of acknowledging an ignored unknown field.
func (u *Update) UnmarshalJSON(data []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	for field := range fields {
		if strings.EqualFold(field, "autopilot_enabled") {
			return errors.New("autopilot_enabled is a startup-only setting")
		}
	}
	type update Update
	return json.Unmarshal(data, (*update)(u))
}

// MaskedAPIKey retains the editor's established sentinel for stored secrets.
const MaskedAPIKey = model.MaskedSecretValue

var fieldNameToEnvKey = config.SettingFields()

// envVarLineRegex recognizes complete assignments, including colon and multiline values.
// Captures: group 1 = optional '#', group 2 = key, group 3 = value.
var configFileMu sync.Mutex

var envVarLineRegex = regexp.MustCompile(`(?s)^[ \t]*(#+[ \t]*)?(?:export[ \t]+)?([A-Za-z_][A-Za-z0-9_.]*)[ \t]*[=:][ \t]*(.*)$`)

// defaultLookup maps field paths to their default string representations.
var defaultLookup = initDefaultLookup()

func initDefaultLookup() map[string]string {
	values := config.DefaultConfig().SettingValues()
	defaults := make(map[string]string, len(values))
	for field, key := range fieldNameToEnvKey {
		defaults[field] = values[key]
	}
	return defaults
}

func BuildView(envMap map[string]string) View {
	cfg, errs := config.ParseSettings(envMap)
	invalid := make(map[string]bool, len(errs))
	for _, err := range errs {
		invalid[err.Field] = true
	}
	// Saved strings may contain literal references; GET never expands them.
	getStr := func(field, fallback string) string {
		if value, ok := envMap[fieldNameToEnvKey[field]]; ok {
			return value
		}
		return fallback
	}
	getDuration := func(field string, fallback time.Duration) string {
		if value := envMap[fieldNameToEnvKey[field]]; value != "" && !invalid[field] {
			return value
		}
		return fallback.String()
	}
	return View{
		APIAddress:      getStr("api_address", cfg.APIAddress),
		ProxyAddress:    getStr("proxy_address", cfg.ProxyAddress),
		DatabaseURI:     maskSecret(getStr("database_uri", cfg.DatabaseURI)),
		ArtifactDir:     getStr("artifact_dir", cfg.ArtifactDir),
		ReqTimeout:      getDuration("req_timeout", cfg.ReqTimeout),
		ShutdownTimeout: getDuration("shutdown_timeout", cfg.ShutdownTimeout),
		Workers:         cfg.Workers,
		RPS:             cfg.RPS,
		Runtime:         ProcessLimitsView{MaxWorkers: cfg.Runtime.MaxWorkers, RPS: cfg.Runtime.RPS},
		MaxBodyBytes:    cfg.MaxBodyBytes,
		TLSSkipVerify:   cfg.TLSSkipVerify,
		TLS: TLSView{
			MinVersion:            cfg.SettingValues()["FFUUZZ_TLS_MIN_VERSION"],
			HandshakeTimeout:      getDuration("tls.handshake_timeout", cfg.TLS.HandshakeTimeout),
			DisableSessionTickets: cfg.TLS.DisableSessionTickets,
		},
		CertCache: CertCacheView{
			MaxEntries: cfg.CertCache.MaxEntries,
			MemoryOnly: cfg.CertCache.MemoryOnly,
			CertDir:    getStr("cert_cache.cert_dir", cfg.CertCache.CertDir),
		},
		LLM: LLMView{
			Mode:             getStr("llm.mode", cfg.LLM.Mode),
			ManagedModel:     getStr("llm.managed_model", cfg.LLM.ManagedModel),
			Enabled:          cfg.LLM.Enabled,
			Provider:         getStr("llm.provider", cfg.LLM.Provider),
			APIKey:           maskSecret(getStr("llm.api_key", cfg.LLM.APIKey)),
			BaseURL:          getStr("llm.base_url", cfg.LLM.BaseURL),
			Model:            getStr("llm.model", cfg.LLM.Model),
			MaxTokens:        cfg.LLM.MaxTokens,
			ContextTokens:    cfg.LLM.ContextTokens,
			ContextPreflight: cfg.LLM.ContextPreflight,
			Timeout:          getDuration("llm.timeout", cfg.LLM.Timeout),
			ResponseFormat:   cfg.LLM.ResponseFormat,
		},
	}
}

// Nonempty secrets are replaced only in public editor views.
func maskSecret(key string) string {
	if key != "" {
		return MaskedAPIKey
	}
	return ""
}
