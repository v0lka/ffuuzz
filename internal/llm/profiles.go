package llm

import (
	"context"
	"errors"
	"net"
	"net/http"
	"sort"

	"ffuuzz/internal/config"
	"ffuuzz/internal/model"
	"ffuuzz/internal/triage"
	"github.com/rs/zerolog"
)

var ErrBackendUnavailable = errors.New("LLM backend is unknown or disabled")

// Construct once at startup: accepted tasks retain immutable provider instances.
type Registry struct {
	providers       map[string]triage.LLMProvider
	agentConfigs    map[string]config.LLMConfig
	agentTransports map[string]*http.Transport
	infos           []model.LLMBackendInfo
	managed         ManagedConnection
}

// ManagedConnection is supplied by the composition root; model transport does
// not install assets or own subprocesses. External profiles never use it.
type ManagedConnection interface {
	Connection() (string, string, error)
	Ready(context.Context) error
	DialContext(context.Context, string, string) (net.Conn, error)
	Wrap(http.RoundTripper) http.RoundTripper
}

func NewRegistry(global config.LLMConfig, named []config.LLMBackendConfig, logger zerolog.Logger, managed ...ManagedConnection) (*Registry, error) {
	r := &Registry{
		providers: make(map[string]triage.LLMProvider), agentConfigs: make(map[string]config.LLMConfig),
		agentTransports: make(map[string]*http.Transport),
	}
	if len(managed) > 0 {
		r.managed = managed[0]
	}
	profiles := append([]config.LLMBackendConfig{{ID: "default", Config: global}}, named...)
	for _, profile := range profiles {
		if _, exists := r.providers[profile.ID]; exists {
			return nil, errors.New("duplicate LLM backend")
		}
		var prepare func(context.Context) error
		var wrap func(http.RoundTripper) http.RoundTripper
		var transport *http.Transport
		if profile.Config.Enabled && profile.Config.Mode == "managed" {
			if r.managed == nil {
				return nil, ErrBackendUnavailable
			}
			url, key, err := r.managed.Connection()
			if err != nil {
				return nil, err
			}
			profile.Config.BaseURL, profile.Config.APIKey = url, key
			prepare, wrap = r.managed.Ready, r.managed.Wrap
			transport = newProviderHTTPTransport()
			transport.DialContext = r.managed.DialContext
		}
		p, err := newProvider(profile.Config, logger, prepare, wrap, transport)
		if err != nil {
			return nil, errors.New("invalid LLM backend configuration")
		}
		r.providers[profile.ID] = p
		info := model.LLMBackendInfo{ID: profile.ID, Provider: profile.Config.Provider, Model: profile.Config.Model, Enabled: p != nil}
		if p != nil {
			resolved, _ := profile.Config.Resolve()
			info.Provider, info.Model = resolved.Provider, resolved.Model
			r.agentConfigs[profile.ID] = resolved
			// Bound idle pools by frozen profiles, not completed role interactions.
			r.agentTransports[profile.ID] = newProviderHTTPTransport()
			if resolved.Mode == "managed" {
				r.agentTransports[profile.ID].DialContext = r.managed.DialContext
			}
		}
		r.infos = append(r.infos, info)
	}
	sort.Slice(r.infos, func(i, j int) bool { return r.infos[i].ID < r.infos[j].ID })
	return r, nil
}

// Missing and explicitly disabled profiles fail identically without echoing input.
func (r *Registry) Get(id string) (triage.LLMProvider, error) {
	if id == "" {
		id = "default"
	}
	if r == nil || r.providers[id] == nil {
		return nil, ErrBackendUnavailable
	}
	return r.providers[id], nil
}

// Agent constructs a caller for one execution policy from a frozen startup
// profile. It does not change the text-workflow provider or perform inference.
func (r *Registry) Agent(id string, opts AgentOptions) (*AgentCaller, error) {
	if id == "" {
		id = "default"
	}
	if r == nil {
		return nil, ErrBackendUnavailable
	}
	cfg, ok := r.agentConfigs[id]
	if !ok {
		return nil, ErrBackendUnavailable
	}
	if opts.ContextTokens == 0 {
		opts.ContextTokens = cfg.ContextTokens
	}
	if cfg.Mode == "managed" {
		opts.Prepare = r.managed.Ready
		opts.WrapTransport = r.managed.Wrap
	}
	return newAgentCaller(cfg, opts, r.agentTransports[id])
}

func (r *Registry) Profiles() []model.LLMBackendInfo {
	if r == nil {
		return []model.LLMBackendInfo{}
	}
	return append([]model.LLMBackendInfo{}, r.infos...)
}
