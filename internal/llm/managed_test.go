package llm

import (
	"context"
	"errors"
	"net"
	"net/http"
	"sync/atomic"
	"testing"

	"ffuuzz/internal/config"
	"github.com/rs/zerolog"
	spark "github.com/v0lka/sp4rk/llm"
)

type managedFixture struct{ calls atomic.Int64 }

func (f *managedFixture) Connection() (string, string, error) {
	return "http://127.0.0.1:19093/v1", "private-fixture", nil
}
func (f *managedFixture) Ready(context.Context) error {
	f.calls.Add(1)
	return errors.New("not prepared fixture")
}
func (f *managedFixture) DialContext(context.Context, string, string) (net.Conn, error) {
	return nil, errors.New("not prepared fixture")
}
func (f *managedFixture) Wrap(t http.RoundTripper) http.RoundTripper { return t }

func TestManagedRegistryConstructionDoesNotStartOrDownload(t *testing.T) {
	f := &managedFixture{}
	c := config.DefaultConfig().LLM
	c.Enabled = true
	c.Mode = "managed"
	r, err := NewRegistry(c, nil, zerolog.Nop(), f)
	if err != nil {
		t.Fatal(err)
	}
	a, err := r.Agent("default", AgentOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if f.calls.Load() != 0 {
		t.Fatal("composition prepared an engine")
	}
	if a.model != "qwen3.5-9b-q5_k_m" || a.maxTokens != 2048 || a.options.ContextTokens != 16384 {
		t.Fatal("wrong profile")
	}
	_, err = a.Call(context.Background(), spark.ChatRequest{Messages: []spark.Message{{Role: "user", Content: "fixture"}}, MaxTokens: 2048})
	if err == nil || f.calls.Load() != 1 {
		t.Fatal("managed readiness not used", err, f.calls.Load())
	}
}

func TestExternalProfileNeverTouchesManagedEngine(t *testing.T) {
	f := &managedFixture{}
	c := config.DefaultConfig().LLM
	c.Enabled = true
	r, err := NewRegistry(c, nil, zerolog.Nop(), f)
	if err != nil {
		t.Fatal(err)
	}
	a, err := r.Agent("", AgentOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if a.options.Prepare != nil || a.options.WrapTransport != nil || f.calls.Load() != 0 {
		t.Fatal("external server used managed hooks")
	}
}

func TestManagedProfileCannotBypassRuntimeOwner(t *testing.T) {
	c := config.DefaultConfig().LLM
	c.Mode = "managed"
	c.Enabled = true
	if _, err := NewProvider(c, zerolog.Nop()); !errors.Is(err, ErrBackendUnavailable) {
		t.Fatal(err)
	}
	if _, err := NewAgentCaller(c, AgentOptions{ContextTokens: 16384}); !errors.Is(err, ErrBackendUnavailable) {
		t.Fatal(err)
	}
}
