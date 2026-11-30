// Package config provides application configuration loading from environment
// variables and CLI flags.
package config

import (
	"crypto/tls"
	"flag"
	"fmt"
	"os"
	"runtime"
	"strings"
	"time"

	"ffuuzz/internal/model"
)

// TLSConfig configures TLS behavior for the MITM proxy and certificate store.
type TLSConfig struct {
	MinVersion            uint16        `json:"min_version"`
	HandshakeTimeout      time.Duration `json:"handshake_timeout"`
	CipherSuites          []uint16      `json:"cipher_suites,omitempty"`
	DisableSessionTickets bool          `json:"disable_session_tickets"`
}

// CertCacheConfig controls the in-memory leaf certificate LRU and root CA storage.
type CertCacheConfig struct {
	MaxEntries int    `json:"max_entries"`
	MemoryOnly bool   `json:"memory_only"`
	CertDir    string `json:"cert_dir"`
}

// LLMConfig configures the LLM provider for AI-assisted triage.
type LLMConfig struct {
	Mode         string `json:"mode"` // external (legacy) or managed.
	ManagedModel string `json:"managed_model"`
	Enabled      bool   `json:"enabled"`
	Provider     string `json:"provider"` // OpenAI-compatible protocol for a local inference server.
	APIKey       string `json:"-"`        // never serialized
	BaseURL      string `json:"base_url"` // optional override
	Model        string `json:"model"`
	MaxTokens    int    `json:"max_tokens"`
	// ContextTokens is the operator-configured loaded server context, not a model-card maximum.
	ContextTokens int           `json:"context_tokens"`
	Timeout       time.Duration `json:"timeout"`
	// ContextPreflight selects native-agent context checking; llama_cpp is an explicit opt-in.
	ContextPreflight string `json:"context_preflight"`
	// Select the structured-output dialect supported by the configured server.
	ResponseFormat string `json:"response_format"`
}

// Config holds the complete application configuration.
type SettingSource string

const (
	SettingDefault     SettingSource = "default"
	SettingFile        SettingSource = "file"
	SettingEnvironment SettingSource = "environment"
	SettingFlag        SettingSource = "flag"
	SettingRuntime     SettingSource = "runtime"
)

// SettingOrigin identifies startup precedence without retaining input secrets.
type SettingOrigin struct {
	Source   SettingSource `json:"source"`
	Fallback bool          `json:"fallback,omitempty"`
}

type Config struct {
	SettingOrigins   map[string]SettingOrigin     `json:"-"`
	Storage          model.StorageLimits          `json:"storage"`
	ProxyToken       string                       `json:"-"`
	Runtime          model.RuntimeLimits          `json:"runtime"`
	ArtifactPipeline model.ArtifactPipelineConfig `json:"artifact_pipeline"`
	DatabasePool     PoolConfig                   `json:"database_pool"`
	ReadScaling      ReadScalingConfig            `json:"read_scaling"`
	// Finding batching is opt-in while preserving single-insert defaults.
	BatchFindings    bool `json:"batch_findings"`
	PauseMLDetectors bool `json:"pause_ml_detectors"`
	// AutopilotEnabled controls public access to the workspace at startup.
	AutopilotEnabled bool            `json:"autopilot_enabled"`
	APIAddress       string          `json:"api_address"`
	ProxyAddress     string          `json:"proxy_address"`
	DatabaseURI      string          `json:"database_uri"`
	ArtifactDir      string          `json:"artifact_dir"`
	ReqTimeout       time.Duration   `json:"req_timeout"`
	ShutdownTimeout  time.Duration   `json:"shutdown_timeout"`
	Workers          int             `json:"workers"` // Legacy setting; process caps live in Runtime.
	RPS              int             `json:"rps"`     // Legacy setting; process caps live in Runtime.
	MaxBodyBytes     int             `json:"max_body_bytes"`
	TLSSkipVerify    bool            `json:"tls_skip_verify"`
	TLS              TLSConfig       `json:"tls"`
	CertCache        CertCacheConfig `json:"cert_cache"`
	LLM              LLMConfig       `json:"llm"`
	// Named connections are server-owned and never serialized with application settings.
	LLMBackends   []LLMBackendConfig `json:"-"`
	LocalModelDir string             `json:"-"` // Optional server-selected cache root.
	MCPToken      string             `json:"-"`
	MCPOrigins    []string           `json:"mcp_origins,omitempty"`
	APITLSCert    string             `json:"-"`
	APITLSKey     string             `json:"-"`
	APIToken      string             `json:"-"`
	APIOrigins    []string           `json:"api_origins,omitempty"`
	// Only inherited listener values and explicit TLS flags override future file edits.
	listenerOverrides map[string]string
}

// DefaultConfig returns a Config populated with safe defaults that work for local
// development.
func DefaultConfig() *Config {
	return &Config{
		Storage:          model.DefaultStorageLimits(),
		Runtime:          model.DefaultRuntimeLimits(),
		ArtifactPipeline: model.DefaultArtifactPipelineConfig(),
		DatabasePool:     DefaultPoolConfig(),
		AutopilotEnabled: true,
		// Restrict network access to this machine by default.
		APIAddress:      "127.0.0.1:8081",
		ProxyAddress:    "127.0.0.1:8080",
		DatabaseURI:     "postgres://ffuuzz:ffuuzz@localhost:5432/ffuuzz?sslmode=disable",
		ArtifactDir:     "./artifacts",
		ReqTimeout:      3 * time.Second,
		ShutdownTimeout: 30 * time.Second,
		Workers:         8,
		RPS:             50,
		MaxBodyBytes:    64 * 1024,
		// Verify upstream certificates unless a test environment explicitly opts out.
		TLSSkipVerify: false,
		TLS: TLSConfig{
			MinVersion:       tls.VersionTLS12,
			HandshakeTimeout: 10 * time.Second,
		},
		CertCache: CertCacheConfig{
			MaxEntries: 1000,
			CertDir:    "certs",
		},
		LLM: LLMConfig{
			Mode:             "external",
			ManagedModel:     "qwen3.5-9b-q5_k_m",
			Enabled:          false,
			Provider:         "openai",
			BaseURL:          "http://127.0.0.1:1234/v1",
			Model:            "openai/gpt-oss-20b",
			Timeout:          120 * time.Second,
			MaxTokens:        4096,
			ContextTokens:    8192,
			ContextPreflight: "estimate",
			ResponseFormat:   "text",
		},
	}
}

// Load reads configuration from environment variables, then overrides with
// CLI flags from args. Pass os.Args[2:] (after subcommand) for args.
func Load(args []string) (*Config, error) {
	return LoadFile(args, ".env")
}

// LoadFile uses the same precedence with an explicitly selected profile file.
func LoadFile(args []string, path string) (*Config, error) {
	listenerOverrides := make(map[string]string)
	for _, key := range listenerEnvironmentKeys {
		if value, present := os.LookupEnv(key); present {
			listenerOverrides[key] = value
		}
	}
	// Load .env file if present. Does not override already-set environment
	// variables (real env takes precedence over .env). Supports ${VAR} and
	// $VAR expansion against (a) the OS environment of the running process
	// and (b) variables defined earlier within the .env file itself.
	// ParseDotEnv keeps process values separate from file syntax.
	// Capture inherited values before loading the file into the environment.
	inherited := make(map[string]bool)
	for field, key := range SettingFields() {
		_, inherited[field] = os.LookupEnv(key)
	}
	if err := loadDotEnv(path); err != nil {
		return nil, FieldError{Field: "config", Message: "configuration file could not be read or parsed"}
	}

	values := make(map[string]string)
	fields := SettingFields()
	for _, key := range fields {
		if value, present := os.LookupEnv(key); value != "" || present && (key == "FFUUZZ_MAX_WORKERS" || key == "FFUUZZ_GLOBAL_RPS") {
			values[key] = value
		}
	}
	cfg, errs := ParseSettings(values)
	cfg.listenerOverrides = listenerOverrides
	cfg.SettingOrigins = make(map[string]SettingOrigin, len(fields))
	for field, key := range fields {
		source := SettingDefault
		if inherited[field] {
			source = SettingEnvironment
		} else if values[key] != "" {
			source = SettingFile
		}
		cfg.SettingOrigins[field] = SettingOrigin{Source: source, Fallback: inherited[field] && values[key] == ""}
	}
	for _, err := range errs {
		// Process caps retain their strict startup validation, including empty values.
		if err.Field == "runtime.max_workers" || err.Field == "runtime.rps" {
			return nil, err
		}
		origin := cfg.SettingOrigins[err.Field]
		origin.Fallback = true
		cfg.SettingOrigins[err.Field] = origin
		// Never silently replace an obsolete provider or unsafe model endpoint.
		if err.Field == "llm.mode" || err.Field == "llm.managed_model" || err.Field == "llm.provider" || err.Field == "llm.base_url" || err.Field == "llm.model" || err.Field == "llm.context_tokens" || err.Field == "llm.context_preflight" || err.Field == "api_address" || err.Field == "proxy_address" {
			return nil, err
		}
		fmt.Fprintf(os.Stderr, "warn: invalid %s: %s\n", fields[err.Field], err.Message)
	}

	// CLI flags override env
	cfg.MCPToken = os.Getenv("FFUUZZ_MCP_TOKEN")
	applyListenerSettings(cfg, os.LookupEnv)
	if origins := os.Getenv("FFUUZZ_MCP_ORIGINS"); origins != "" {
		for _, origin := range strings.Split(origins, ",") {
			cfg.MCPOrigins = append(cfg.MCPOrigins, strings.TrimSpace(origin))
		}
	}
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.StringVar(&cfg.APITLSCert, "api-tls-cert", cfg.APITLSCert, "Control API TLS certificate file")
	fs.StringVar(&cfg.APITLSKey, "api-tls-key", cfg.APITLSKey, "Control API TLS private key file")
	fs.StringVar(&cfg.APIAddress, "a", cfg.APIAddress, "Control API listen address")
	fs.StringVar(&cfg.ProxyAddress, "p", cfg.ProxyAddress, "MITM proxy listen address")
	fs.StringVar(&cfg.DatabaseURI, "d", cfg.DatabaseURI, "PostgreSQL connection URI")
	fs.StringVar(&cfg.ArtifactDir, "o", cfg.ArtifactDir, "Artifact storage directory")
	fs.StringVar(&cfg.CertCache.CertDir, "cert-dir", cfg.CertCache.CertDir, "Certificate directory")
	fs.IntVar(&cfg.MaxBodyBytes, "max-body", cfg.MaxBodyBytes, "Max body bytes to record")
	fs.IntVar(&cfg.CertCache.MaxEntries, "cert-cache-size", cfg.CertCache.MaxEntries, "Certificate LRU cache max entries")
	fs.BoolVar(&cfg.CertCache.MemoryOnly, "cert-memory-only", cfg.CertCache.MemoryOnly, "Keep certs in memory only (no disk)")
	fs.BoolVar(&cfg.TLS.DisableSessionTickets, "tls-no-tickets", cfg.TLS.DisableSessionTickets, "Disable TLS session tickets")
	fs.BoolVar(&cfg.TLSSkipVerify, "tls-skip-verify", cfg.TLSSkipVerify, "Skip TLS certificate verification for upstream connections")
	fs.BoolVar(&cfg.AutopilotEnabled, "autopilot-enabled", cfg.AutopilotEnabled, "Enable the Autopilot workspace (requires explicit task approval)")

	// LLM flags
	fs.BoolVar(&cfg.LLM.Enabled, "llm-enabled", cfg.LLM.Enabled, "Enable LLM-assisted triage")
	fs.StringVar(&cfg.LLM.Provider, "llm-provider", cfg.LLM.Provider, "Local model protocol: openai")
	fs.StringVar(&cfg.LLM.Model, "llm-model", cfg.LLM.Model, "LLM model name")
	fs.IntVar(&cfg.LLM.ContextTokens, "llm-context-tokens", cfg.LLM.ContextTokens, "Loaded local model context tokens (does not resize the server)")
	fs.StringVar(&cfg.LLM.ContextPreflight, "llm-context-preflight", cfg.LLM.ContextPreflight, "Native autopilot context check: estimate or llama_cpp (requires a compatible llama.cpp server)")

	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	if cfg.LLM.ContextPreflight == "" {
		cfg.LLM.ContextPreflight = DefaultConfig().LLM.ContextPreflight
	}
	// Explicit flags win even when they happen to equal a default value.
	flagFields := map[string]string{"a": "api_address", "p": "proxy_address", "d": "database_uri", "o": "artifact_dir", "cert-dir": "cert_cache.cert_dir", "max-body": "max_body_bytes", "cert-cache-size": "cert_cache.max_entries", "cert-memory-only": "cert_cache.memory_only", "tls-no-tickets": "tls.disable_session_tickets", "tls-skip-verify": "tls_skip_verify", "autopilot-enabled": "autopilot_enabled", "llm-enabled": "llm.enabled", "llm-provider": "llm.provider", "llm-model": "llm.model", "llm-context-tokens": "llm.context_tokens", "llm-context-preflight": "llm.context_preflight"}
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "api-tls-cert":
			cfg.listenerOverrides["FFUUZZ_API_TLS_CERT"] = cfg.APITLSCert
		case "api-tls-key":
			cfg.listenerOverrides["FFUUZZ_API_TLS_KEY"] = cfg.APITLSKey
		}
		if field := flagFields[f.Name]; field != "" {
			cfg.SettingOrigins[field] = SettingOrigin{Source: SettingFlag}
		}
	})
	if errs := ValidateSettings(cfg); len(errs) > 0 {
		return nil, errs[0]
	}
	if cfg.MCPToken != "" && len(cfg.MCPToken) < 32 {
		return nil, fmt.Errorf("FFUUZZ_MCP_TOKEN must contain at least 32 bytes")
	}
	if err := validateAPIToken(cfg.APIToken); err != nil {
		return nil, err
	}
	for _, origin := range cfg.APIOrigins {
		if _, err := NormalizeAPIOrigin(origin); err != nil {
			return nil, err
		}
	}

	if err := cfg.loadPerformance(); err != nil {
		return nil, err
	}
	backends, err := ParseLLMBackends(os.Getenv("FFUUZZ_LLM_BACKENDS"), os.LookupEnv)
	if err != nil {
		return nil, err
	}
	cfg.LLMBackends = backends
	cfg.LocalModelDir = os.Getenv("FFUUZZ_LOCAL_MODEL_DIR")
	return cfg, nil
}

// loadDotEnv parses references through ParseDotEnv and sets only environment
// keys that are not already present. Escaped and single-quoted dollars stay
// literal, including values saved by the configuration API.
// Returns nil if the file does not exist (the .env file is optional).
func loadDotEnv(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}

	envMap, err := ParseDotEnv(data, os.LookupEnv)
	if err != nil {
		return err
	}

	// Warn about secret-bearing POSIX files without changing externally managed permissions.
	secret := false
	for _, key := range []string{"FFUUZZ_API_TOKEN", "FFUUZZ_PROXY_TOKEN", "FFUUZZ_MCP_TOKEN", "FFUUZZ_LLM_API_KEY", "FFUUZZ_DATABASE_URI", "FFUUZZ_DB_READ_REPLICA_URI", "FFUUZZ_LLM_BACKENDS", "DB_PASS"} {
		secret = secret || envMap[key] != ""
	}
	if info, err := os.Stat(path); secret && runtime.GOOS != "windows" && err == nil && info.Mode().Perm()&0077 != 0 {
		fmt.Fprintln(os.Stderr, "warn: configuration file contains secrets and is accessible to other users; restrict its permissions to the owning user (chmod 600)")
	}

	for key, value := range envMap {
		if _, exists := os.LookupEnv(key); !exists {
			_ = os.Setenv(key, value)
		}
	}
	return nil
}
