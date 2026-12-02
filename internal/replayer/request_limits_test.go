package replayer_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/mutate"
	"ffuuzz/internal/replayer"
	"github.com/rs/zerolog"
)

// Exercise the real transport after mutation, including growth across the old 8 MiB cap.
func TestMutationBodyBudgetMatchesReplay(t *testing.T) {
	var received atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n, err := io.Copy(io.Discard, r.Body)
		if err != nil {
			t.Error(err)
		}
		received.Store(n)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	cfg := model.MutationConfig{PrimitiveBody: true, Primitive: []string{"bitflip"}, MaxBodyLen: model.MaxHTTPRequestBytes}
	for _, tc := range []struct {
		name string
		size int
		op   string
	}{
		{"above_old_cap", (8 << 20) + 1, "bitflip"},
		{"growth_crosses_old_cap", 8 << 20, "block_op"},
		{"exact_current_cap", model.MaxHTTPRequestBytes, "bitflip"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg.Primitive = []string{tc.op}
			p := mutate.NewPipeline(cfg, mutate.PipelineResources{})
			ex := model.Exchange{Request: model.RequestData{Method: "POST", Path: "/body", BodyB64: base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("a"), tc.size))}}
			candidate := p.Mutate(ex, rand.New(rand.NewSource(0)), 1)
			if candidate.Status != mutate.MutationApplied {
				t.Fatal("candidate rejected", candidate.Reason)
			}
			want, err := base64.StdEncoding.DecodeString(candidate.Exchange.Request.BodyB64)
			if err != nil {
				t.Fatal(err)
			}
			if tc.op == "block_op" && len(want) <= 8<<20 {
				t.Fatal("growth fixture no longer crosses old cap")
			}
			rep := replayer.New(server.Client(), zerolog.Nop())
			rep.Requests = p.RequestLimits()
			for _, worker := range []bool{false, true} {
				var wc *replayer.WorkerContext
				if worker {
					wc = replayer.NewWorkerContext(5*time.Second, zerolog.Nop())
				}
				result := rep.ReplayExchange(context.Background(), candidate.Exchange, server.URL, wc)
				if result.Err != nil || received.Load() != int64(len(want)) {
					t.Fatalf("worker=%t replay failed: %v, received=%d want=%d", worker, result.Err, received.Load(), len(want))
				}
			}
		})
	}
}

// Adjacent decoded lengths can share a base64 length; both guards are required.
func TestReplayRejectsValidBase64AboveHardBodyCap(t *testing.T) {
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer srv.Close()
	ex := model.Exchange{Request: model.RequestData{Method: "POST", Path: "/body", BodyB64: base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("b"), model.MaxHTTPRequestBytes+1))}}
	p := mutate.NewPipeline(model.MutationConfig{PrimitiveBody: true, Primitive: []string{"bitflip"}, MaxBodyLen: model.MaxHTTPRequestBytes}, mutate.PipelineResources{})
	if got := p.Mutate(ex, rand.New(rand.NewSource(0)), 1); got.Status == mutate.MutationApplied {
		t.Fatal("over-budget mutation accepted")
	}
	result := replayer.New(srv.Client(), zerolog.Nop()).ReplayExchange(context.Background(), ex, srv.URL, nil)
	if result.Err == nil || result.RequestSent || calls.Load() != 0 {
		t.Fatal("oversized decoded body was sent")
	}
}

// The same resolved bounds apply after templating, before target traffic starts.
func TestReplayHonorsRunRequestLimits(t *testing.T) {
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(204)
	}))
	defer server.Close()
	rep := replayer.New(server.Client(), zerolog.Nop())
	rep.Requests = model.HTTPRequestLimits{MaxURLLen: 16, MaxHdrLen: 8, MaxBodyLen: 10}
	for _, tc := range []struct {
		name      string
		request   model.RequestData
		variables map[string]string
	}{
		{"body", model.RequestData{BodyB64: base64.StdEncoding.EncodeToString([]byte(strings.Repeat("b", 11)))}, nil},
		{"body_substitution", model.RequestData{BodyB64: base64.StdEncoding.EncodeToString([]byte("{{x}}"))}, map[string]string{"x": strings.Repeat("b", 11)}},
		{"target_substitution", model.RequestData{Path: "/{{x}}"}, map[string]string{"x": strings.Repeat("p", 16)}},
		{"combined_target", model.RequestData{Path: "/12345678", Query: "12345678"}, nil},
		{"bare_query", model.RequestData{Path: "/123456789012345", ForceQuery: true}, nil},
		{"header_substitution", model.RequestData{Headers: map[string][]string{"X-Probe": {"{{x}}"}}}, map[string]string{"x": strings.Repeat("h", 9)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := tc.request
			req.Method = "POST"
			if req.Path == "" {
				req.Path = "/"
			}
			wc := replayer.NewWorkerContext(time.Second, zerolog.Nop())
			wc.Variables = tc.variables
			result := rep.ReplayExchange(context.Background(), model.Exchange{Request: req}, server.URL, wc)
			if result.Err == nil || result.RequestSent || result.FailurePhase != replayer.PhaseBeforeRequest {
				t.Fatal("out-of-budget request accepted")
			}
		})
	}
	if calls.Load() != 0 {
		t.Fatal("rejected request reached target")
	}
	valid := model.Exchange{Request: model.RequestData{Method: "POST", Path: "/ok", BodyB64: base64.StdEncoding.EncodeToString([]byte("0123456789")), Headers: map[string][]string{"X-Probe": {"12345678"}}}}
	if result := rep.ReplayExchange(context.Background(), valid, server.URL, nil); result.Err != nil || calls.Load() != 1 {
		t.Fatal("boundary request rejected", result.Err)
	}
}

func TestReplayRejectsBaseDelimitersBeforeTraffic(t *testing.T) {
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer srv.Close()
	for _, suffix := range []string{"#", "#fragment", "?", "?fixed=1"} {
		result := replayer.New(srv.Client(), zerolog.Nop()).ReplayExchange(context.Background(), model.Exchange{Request: model.RequestData{Method: "GET", Path: "/probe", Query: "q=2"}}, srv.URL+suffix, nil)
		if result.Err == nil || result.RequestSent {
			t.Fatal("base delimiter accepted", suffix)
		}
	}
	if calls.Load() != 0 {
		t.Fatal("invalid base sent traffic")
	}
}
