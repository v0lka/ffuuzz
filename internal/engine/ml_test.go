package engine

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/replayer"
	"github.com/rs/zerolog"
)

func TestMLControlsShareCacheAndActualPrefixBudget(t *testing.T) {
	for _, scenario := range []string{"shared_cache", "exact_budget", "prefix_budget", "scope_auth", "expired", "concurrent"} {
		t.Run(scenario, func(t *testing.T) {
			var calls atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := calls.Add(1)
				w.Header().Set("Content-Type", "text/plain")
				_, _ = w.Write([]byte(strings.Repeat("n", int(n%7)+1)))
			}))
			defer server.Close()
			control := model.RecordingSession{ID: "clean", Entries: []model.Exchange{{RequestID: "target", Request: model.RequestData{Method: "GET", Path: "/clean"}}}}
			idx := 0
			budget := 128
			if scenario == "exact_budget" || scenario == "prefix_budget" {
				budget = 32
			}
			if scenario == "prefix_budget" {
				control.Entries = append([]model.Exchange{{RequestID: "login", Request: model.RequestData{Method: "GET", Path: "/login"}}}, control.Entries...)
				idx = 1
			}
			runtime := newMLRuntime(model.MLConfig{IsolationForest: model.IsolationConfig{Enabled: true, TrainingSamples: 32}, MaxControlRequests: budget}, time.Minute, nil)
			rep := replayer.New(server.Client(), zerolog.Nop())
			candidate := replayer.ExchangeResult{StatusCode: 200, RequestSent: true, DurationMs: 10000, TimeoutMs: 1000, RespBody: []byte(strings.Repeat("X", 10000))}
			eval := func() {
				i, _ := runtime.evaluate(context.Background(), control, idx, candidate, server.URL, time.Second, nil, false, newControlReplayFactory(rep))
				if scenario == "prefix_budget" {
					if i.State != "budget_exhausted" || i.ReasonCode != "ML_CONTROL_BUDGET" || i.Score != nil {
						t.Error(i)
					}
				} else if i.State != "ready" {
					t.Error(i)
				}
			}
			eval()
			want := int64(32)
			switch scenario {
			case "shared_cache", "exact_budget":
				eval()
			case "scope_auth":
				control.Entries[0].Request.Headers = map[string][]string{"Authorization": {"Bearer changed"}}
				eval()
				want = 64
			case "expired":
				for _, b := range runtime.cache {
					b.Isolation.ExpiresAt = time.Now().Add(-time.Second)
				}
				eval()
				want = 64
			case "concurrent":
				var wg sync.WaitGroup
				for range 4 {
					wg.Add(1)
					go func() { defer wg.Done(); eval() }()
				}
				wg.Wait()
			}
			stats := runtime.snapshot()
			if calls.Load() != want || stats.ControlRequests != want {
				t.Fatal("transport budget mismatch", calls.Load(), stats)
			}
			if scenario == "prefix_budget" && stats.IsolationForest.LastReasonCode != "ML_CONTROL_BUDGET" {
				t.Fatal(stats)
			}
		})
	}
}

func TestMLDisabledMissingAndCancelledDoNotProbe(t *testing.T) {
	if newMLRuntime(model.MLConfig{}, time.Minute, nil) != nil {
		t.Fatal("disabled runtime allocated")
	}
	runtime := newMLRuntime(model.MLConfig{Embeddings: model.EmbeddingDetectorConfig{Enabled: true}}, time.Minute, nil)
	control := model.RecordingSession{Entries: []model.Exchange{{RequestID: "target", Request: model.RequestData{Method: "GET", Path: "/clean"}}}}
	i, e := runtime.evaluate(context.Background(), control, 0, replayer.ExchangeResult{}, "http://127.0.0.1:1", time.Second, nil, false, newControlReplayFactory(replayer.New(nil, zerolog.Nop())))
	if i.State != "disabled" || e.State != "unavailable" || runtime.snapshot().ControlRequests != 0 {
		t.Fatal(i, e)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	runtime.gate <- struct{}{}
	_, e = runtime.evaluate(ctx, control, 0, replayer.ExchangeResult{}, "http://127.0.0.1:1", time.Second, nil, false, newControlReplayFactory(replayer.New(nil, zerolog.Nop())))
	if e.Score != nil || e.State != "unavailable" {
		t.Fatal(e)
	}
	<-runtime.gate
	for n := 0; n < 40; n++ {
		control.ID = strconv.Itoa(n)
		control.Entries[0].Request.Path = "/" + control.ID
		runtime.evaluate(context.Background(), control, 0, replayer.ExchangeResult{}, "http://127.0.0.1:1", time.Second, nil, false, newControlReplayFactory(replayer.New(nil, zerolog.Nop())))
	}
	if len(runtime.cache) != 32 || len(runtime.order) != 32 {
		t.Fatal("unbounded cache", len(runtime.cache))
	}
}
