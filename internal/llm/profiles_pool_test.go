package llm

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/config"
	"github.com/rs/zerolog"
)

// Registry callers use real sockets while the native model is a bounded fixture.
func registryPoolFixture(t *testing.T, endpoint string) *Registry {
	t.Helper()
	cfg := config.LLMConfig{Enabled: true, Model: "fixture-local", BaseURL: endpoint + "/v1", MaxTokens: 256, Timeout: 5 * time.Second}
	r, err := NewRegistry(cfg, []config.LLMBackendConfig{{ID: "other", Config: cfg}, {ID: "disabled"}}, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// Capture the owned pool without depending on Registry's storage representation.
func registryPoolTransport(t *testing.T, base http.RoundTripper) *http.Transport {
	t.Helper()
	bounded, ok := base.(boundedProviderTransport)
	if !ok {
		t.Fatal("caller wrapper did not enclose bounded response transport")
	}
	pool, ok := bounded.base.(*http.Transport)
	if !ok {
		t.Fatal("caller did not use the owned HTTP transport")
	}
	return pool
}

func registryPoolWait(t *testing.T, event <-chan struct{}, reason string) {
	t.Helper()
	select {
	case <-event:
	case <-time.After(2 * time.Second):
		t.Fatal(reason)
	}
}

// Sequential short-lived callers reuse one profile pool, without sharing sessions.
func TestRegistryAgentPoolReusesConnectionsWithinFrozenProfile(t *testing.T) {
	var opened, requests atomic.Int32
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		writeAgentEnvelope(t, w, agentEnvelope("finish", `{"answer":"done"}`))
	}))
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			opened.Add(1)
		}
	}
	server.Start()
	defer server.Close()
	r := registryPoolFixture(t, server.URL)
	var shared *http.Transport
	var previous *AgentCaller
	for i := range 10 {
		profile := "default"
		switch i {
		case 8:
			profile = "other"
		case 9:
			profile = ""
		}
		var captured *http.Transport
		caller, err := r.Agent(profile, AgentOptions{ContextTokens: 8192, RequireExplicitFinish: true, WrapTransport: func(base http.RoundTripper) http.RoundTripper {
			captured = registryPoolTransport(t, base)
			return base
		}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(captured.CloseIdleConnections)
		if previous != nil && (caller == previous || caller.router == previous.router || caller.private == previous.private) {
			t.Fatal("profile reuse shared a caller, router or private session")
		}
		if shared == nil {
			shared = captured
			if shared.IdleConnTimeout != 90*time.Second {
				t.Fatal("profile changed the bounded idle lifetime")
			}
		} else if profile == "other" {
			if captured == shared {
				t.Fatal("pool was shared across profiles")
			}
		} else if captured != shared {
			t.Fatal("pool was recreated within a profile")
		}
		if _, err := caller.Call(context.Background(), agentRequest()); err != nil {
			t.Fatal(err)
		}
		caller.ClearPrivateContext()
		previous = caller
		wantOpened := int32(1)
		if i >= 8 {
			wantOpened = 2
		}
		if opened.Load() != wantOpened {
			t.Fatalf("new caller changed the profile connection pool: opened=%d want=%d", opened.Load(), wantOpened)
		}
	}
	var wrapped atomic.Int32
	if caller, err := r.Agent("disabled", AgentOptions{WrapTransport: func(base http.RoundTripper) http.RoundTripper { wrapped.Add(1); return base }}); caller != nil || !errors.Is(err, ErrBackendUnavailable) {
		t.Fatal("disabled profile created a caller", err)
	}
	if requests.Load() != 10 || opened.Load() != 2 || wrapped.Load() != 0 {
		t.Fatal("caller construction or disabled profile performed unexpected I/O")
	}
}

// Shared sockets must not share private continuation, admission or finish policy.
func TestRegistryAgentPoolKeepsPrivateContextAndCloneOwnership(t *testing.T) {
	const privateA = privateContextCanary + "POOL_A"
	const privateB = privateContextCanary + "POOL_B"
	var requests, opened atomic.Int32
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		found := privateContextWire(t, r)
		switch requests.Add(1) {
		case 1, 2:
			if len(found) != 0 {
				t.Error("new caller inherited another private continuation")
			}
			id, text := "pool-a-read", privateA
			if requests.Load() == 2 {
				id, text = "pool-b-read", privateB
			}
			writeAgentEnvelope(t, w, privateContextEnvelope(id, "inspect_inputs", `{"selection":{"limit":2}}`, map[string]any{"reasoning_content": text}))
		case 3:
			if len(found) != 0 {
				t.Error("structured clone inherited private continuation")
			}
			writeAgentEnvelope(t, w, agentEnvelope("finish", `{"status":"complete","items":[]}`))
		case 4:
			if len(found) != 1 || found["pool-b-read"]["reasoning_content"] != privateB {
				t.Error("caller B lost its private continuation or inherited caller A")
			}
			writeAgentEnvelope(t, w, agentEnvelope("finish", `{"answer":"B done"}`))
		case 5:
			if len(found) != 1 || found["pool-a-read"]["reasoning_content"] != privateA {
				t.Error("clearing B or the clone discarded caller A's private continuation")
			}
			writeAgentEnvelope(t, w, agentEnvelope("finish", `{"answer":"A done"}`))
		default:
			t.Error("private interaction repeated I/O")
		}
	}))
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			opened.Add(1)
		}
	}
	server.Start()
	defer server.Close()
	r := registryPoolFixture(t, server.URL)
	var admitted, settled, observed [2]atomic.Int32
	var pools [2]*http.Transport
	callers := make([]*AgentCaller, 2)
	for i := range callers {
		caller, err := r.Agent("default", AgentOptions{ContextTokens: 8192, RequireExplicitFinish: true,
			WrapTransport: func(base http.RoundTripper) http.RoundTripper { pools[i] = registryPoolTransport(t, base); return base },
			Admit: func(ctx context.Context, request AgentCallRequest) (context.Context, func(AgentCallUsage) error, error) {
				admitted[i].Add(1)
				if request.ModelIdentity != "openai/fixture-local" || request.OutputTokens != 128 || request.InputTokens <= 0 {
					t.Error("profile pool changed per-caller admission")
				}
				return ctx, func(AgentCallUsage) error { settled[i].Add(1); return nil }, nil
			},
			UsageObserver: func(usage AgentCallUsage) {
				observed[i].Add(1)
				if !usage.Attempted || usage.Failed || usage.Estimated || usage.InputTokens != 35 || usage.OutputTokens != 12 {
					t.Error("profile pool changed per-caller settlement or observation")
				}
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		callers[i] = caller
		t.Cleanup(pools[i].CloseIdleConnections)
	}
	a, b := callers[0], callers[1]
	requestA, requestB := privateContextRequest(), privateContextRequest()
	responseA, err := a.Call(context.Background(), requestA)
	if err != nil {
		t.Fatal(err)
	}
	privateContextPublic(t, responseA)
	responseB, err := b.Call(context.Background(), requestB)
	if err != nil {
		t.Fatal(err)
	}
	privateContextPublic(t, responseB)
	clone := a.WithStructuredFinish().(*AgentCaller)
	if clone.private == a.private || clone.private == b.private || a.private == b.private || clone.router != a.router || b.router == a.router {
		t.Fatal("clone or independent caller changed router/private ownership")
	}
	if response, err := clone.Call(context.Background(), structuredFinishRequest()); err != nil {
		t.Fatal(err)
	} else {
		privateContextPublic(t, response)
	}
	clone.ClearPrivateContext()
	if response, err := b.Call(context.Background(), privateContextContinuation(requestB, responseB, "B inputs ready")); err != nil {
		t.Fatal(err)
	} else {
		privateContextPublic(t, response)
	}
	b.ClearPrivateContext()
	if response, err := a.Call(context.Background(), privateContextContinuation(requestA, responseA, "A inputs ready")); err != nil {
		t.Fatal(err)
	} else {
		privateContextPublic(t, response)
	}
	a.ClearPrivateContext()
	for i, want := range []int32{3, 2} {
		if admitted[i].Load() != want || settled[i].Load() != want || observed[i].Load() != want {
			t.Fatal("caller or clone used another task's accounting hooks", i)
		}
	}
	if requests.Load() != 5 || opened.Load() != 1 || pools[0] != pools[1] {
		t.Fatal("independent native interactions did not reuse exactly one profile connection")
	}
}

// Cancelling one caller or closing idle sockets cannot terminate another exchange.
func TestRegistryAgentPoolCancellationAndIdleCleanupKeepOtherCaller(t *testing.T) {
	started := make(chan struct{}, 2)
	cancelled := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		var wire struct{ Messages []struct{ Content string } }
		if json.NewDecoder(r.Body).Decode(&wire) != nil || len(wire.Messages) != 1 {
			t.Error("invalid cancellation fixture request")
			return
		}
		started <- struct{}{}
		if wire.Messages[0].Content == "cancel this caller" {
			<-r.Context().Done()
			close(cancelled)
			return
		}
		select {
		case <-release:
			writeAgentEnvelope(t, w, agentEnvelope("finish", `{"answer":"other caller completed"}`))
		case <-r.Context().Done():
			t.Error("another caller cancelled this active exchange")
		}
	}))
	defer server.Close()
	defer once.Do(func() { close(release) })
	r := registryPoolFixture(t, server.URL)
	var pools [2]*http.Transport
	callers := make([]*AgentCaller, 2)
	for i := range callers {
		caller, err := r.Agent("default", AgentOptions{ContextTokens: 8192, RequireExplicitFinish: true, WrapTransport: func(base http.RoundTripper) http.RoundTripper { pools[i] = registryPoolTransport(t, base); return base }})
		if err != nil {
			t.Fatal(err)
		}
		callers[i] = caller
		t.Cleanup(pools[i].CloseIdleConnections)
	}
	ctxA, cancelA := context.WithCancel(context.Background())
	defer cancelA()
	ctxB, cancelB := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelB()
	doneA, doneB := make(chan error, 1), make(chan error, 1)
	requestA, requestB := agentRequest(), agentRequest()
	requestA.Messages[0].Content = "cancel this caller"
	go func() { _, err := callers[0].Call(ctxA, requestA); doneA <- err }()
	go func() { _, err := callers[1].Call(ctxB, requestB); doneB <- err }()
	registryPoolWait(t, started, "first caller did not reach the server")
	registryPoolWait(t, started, "second caller did not reach the server")
	pools[0].CloseIdleConnections()
	cancelA()
	select {
	case err := <-doneA:
		if !errors.Is(err, context.Canceled) {
			t.Fatal("caller lost cancellation identity", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancelled caller did not release its exchange")
	}
	registryPoolWait(t, cancelled, "server did not observe caller cancellation")
	select {
	case err := <-doneB:
		t.Fatal("other caller stopped before its response was released", err)
	default:
	}
	once.Do(func() { close(release) })
	select {
	case err := <-doneB:
		if err != nil {
			t.Fatal("other caller failed after peer cancellation", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("other caller did not complete")
	}
	if requests.Load() != 2 || pools[0] != pools[1] {
		t.Fatal("cancellation retried I/O or callers did not share their profile pool")
	}
}

// Profile reuse retains the existing idle timeout rather than keeping sockets forever.
func TestRegistryAgentPoolExpiresIdleConnections(t *testing.T) {
	var opened, requests atomic.Int32
	closed := make(chan struct{}, 4)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		writeAgentEnvelope(t, w, agentEnvelope("finish", `{"answer":"done"}`))
	}))
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		switch state {
		case http.StateNew:
			opened.Add(1)
		case http.StateClosed:
			select {
			case closed <- struct{}{}:
			default:
			}
		}
	}
	server.Start()
	defer server.Close()
	r := registryPoolFixture(t, server.URL)
	var pool *http.Transport
	first, err := r.Agent("default", AgentOptions{ContextTokens: 8192, WrapTransport: func(base http.RoundTripper) http.RoundTripper {
		pool = registryPoolTransport(t, base)
		if pool.IdleConnTimeout != 90*time.Second {
			t.Fatal("default idle timeout changed")
		}
		// Configure the short test lifetime before this pool has any active I/O.
		pool.IdleConnTimeout = 50 * time.Millisecond
		return base
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.CloseIdleConnections)
	if _, err := first.Call(context.Background(), agentRequest()); err != nil {
		t.Fatal(err)
	}
	registryPoolWait(t, closed, "shared idle connection did not expire")
	var nextPool *http.Transport
	next, err := r.Agent("", AgentOptions{ContextTokens: 8192, WrapTransport: func(base http.RoundTripper) http.RoundTripper { nextPool = registryPoolTransport(t, base); return base }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nextPool.CloseIdleConnections)
	if _, err := next.Call(context.Background(), agentRequest()); err != nil {
		t.Fatal(err)
	}
	if nextPool != pool || opened.Load() != 2 || requests.Load() != 2 {
		t.Fatal("expired connection was reused or caller created an independent pool")
	}
}
