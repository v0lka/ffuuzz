package llm

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/config"
	"github.com/rs/zerolog"
)

// Keep the lease around bounded body reads, including native metadata and counting.
type poolPreflightLease struct {
	base   http.RoundTripper
	active *atomic.Int32
}

func (t poolPreflightLease) RoundTrip(r *http.Request) (*http.Response, error) {
	t.active.Add(1)
	defer t.active.Add(-1)
	return t.base.RoundTrip(r)
}

// Pool reuse must not cache exact counts, share hooks or release body ownership early.
func TestRegistryAgentPoolPreservesExactPreflightAndResponseLease(t *testing.T) {
	var opened, counts, chats, prepared atomic.Int32
	entered, release := make(chan struct{}, 1), make(chan struct{}, 1)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fixture-key" || prepared.Load() == 0 {
			t.Error("profile credentials or preparation lost before preflight")
		}
		if contextPreflightMetadata(t, w, r) {
			return
		}
		switch r.URL.Path {
		case "/prefix/v1/chat/completions/input_tokens":
			counts.Add(1)
			writeAgentEnvelope(t, w, map[string]any{"object": "response.input_tokens", "input_tokens": 700})
		case "/prefix/v1/chat/completions":
			chats.Add(1)
			body, err := json.Marshal(agentEnvelope("finish", `{"answer":"done"}`))
			if err != nil {
				t.Error(err)
				return
			}
			cut := len(body) / 2
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(body[:cut])
			w.(http.Flusher).Flush()
			entered <- struct{}{}
			select {
			case <-release:
				_, _ = w.Write(body[cut:])
			case <-r.Context().Done():
			}
		default:
			t.Error("unexpected exact-preflight endpoint")
			http.NotFound(w, r)
		}
	}))
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			opened.Add(1)
		}
	}
	server.Start()
	t.Cleanup(server.Close)
	registry, err := NewRegistry(config.LLMConfig{Enabled: true, Model: "fixture-local", BaseURL: server.URL + "/prefix/v1", APIKey: "fixture-key", ContextPreflight: "llama_cpp", ContextTokens: 8192, MaxTokens: 256, Timeout: time.Second}, nil, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	var shared *http.Transport
	var previous *AgentCaller
	for index := range 2 {
		var active, admitted, settled atomic.Int32
		caller, err := registry.Agent("", AgentOptions{
			RequireExplicitFinish: true,
			Prepare:               func(context.Context) error { prepared.Add(1); return nil },
			WrapTransport: func(base http.RoundTripper) http.RoundTripper {
				pool := base.(boundedProviderTransport).base.(*http.Transport)
				if shared != nil && shared != pool {
					t.Error("exact callers did not reuse the profile pool")
				}
				shared = pool
				t.Cleanup(pool.CloseIdleConnections)
				return poolPreflightLease{base, &active}
			},
			Admit: func(ctx context.Context, request AgentCallRequest) (context.Context, func(AgentCallUsage) error, error) {
				admitted.Add(1)
				if request.InputTokens != 700 || request.ModelIdentity != "openai/fixture-local" || counts.Load() != int32(index+1) {
					t.Error("admission did not follow this caller's exact count")
				}
				return ctx, func(AgentCallUsage) error { settled.Add(1); return nil }, nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if caller.preflight == nil || previous != nil && (caller.preflight == previous.preflight || caller.router == previous.router || caller.private == previous.private) {
			t.Fatal("profile pool shared mutable caller state")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		t.Cleanup(cancel)
		done := make(chan error, 1)
		go func() { _, err := caller.Call(ctx, agentRequest()); done <- err }()
		select {
		case <-entered:
			if active.Load() != 1 {
				t.Error("response headers released the body lease")
			}
			release <- struct{}{}
		case err := <-done:
			t.Fatal("call stopped before its body was released", err)
		case <-ctx.Done():
			t.Fatal("exact-preflight call did not reach generation", ctx.Err())
		}
		if err := <-done; err != nil || active.Load() != 0 || admitted.Load() != 1 || settled.Load() != 1 {
			t.Fatal("pool reuse changed response completion or accounting", err, active.Load(), admitted.Load(), settled.Load())
		}
		cancel()
		previous = caller
	}
	if counts.Load() != 2 || chats.Load() != 2 || prepared.Load() != 2 || opened.Load() != 1 {
		t.Fatal("pool reuse repeated inference or cached a preflight result", counts.Load(), chats.Load(), prepared.Load(), opened.Load())
	}
}
