package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/replayer"
	"github.com/rs/zerolog"
)

func TestVisualizationMeasuresSentPrimaryExchangesAndRealIntervals(t *testing.T) {
	now := time.Unix(100, 0).UTC()
	ex := model.Exchange{Request: model.RequestData{Method: "GET", Path: "/items/123?token=private"}}
	v := newVisualizationTracker([]model.RecordingSession{{Entries: []model.Exchange{ex}}}, now)
	if got := v.snapshot(); got.Endpoints[0].RequestsSent != 0 || got.Endpoints[0].Path != "/items/{_}" {
		t.Fatalf("seed is not coverage: %+v", got)
	}
	v.exchange(ex, replayer.ExchangeResult{StatusCode: 200, DurationMs: 50}, true)
	v.exchange(ex, replayer.ExchangeResult{RequestSent: true, StatusCode: 200, DurationMs: 50}, true)
	v.exchange(ex, replayer.ExchangeResult{RequestSent: true, StatusCode: 503, DurationMs: 200}, false)
	v.exchange(ex, replayer.ExchangeResult{RequestSent: true, Err: errors.New("timeout"), DurationMs: 9000}, true)
	v.exchange(ex, replayer.ExchangeResult{RequestSent: true, StatusCode: 200, BodyTruncated: true, DurationMs: 10}, false)
	v.test()
	v.test()
	v.finding("GET", "/items/999")
	v.sample(now.Add(2 * time.Second))
	got := v.snapshot()
	if got.RequestsSent != 4 || got.RequestErrors != 1 || got.LatencySamples != 2 || got.LatencySumMs != 250 || got.Latency[1].Count != 1 || got.Latency[3].Count != 1 {
		t.Fatalf("invalid measurements: %+v", got)
	}
	if got.Endpoints[0].MutationsApplied != 2 || got.Endpoints[0].Findings != 1 || got.Endpoints[0].Errors != 1 {
		t.Fatalf("invalid coverage: %+v", got.Endpoints)
	}
	point := got.Points[len(got.Points)-1]
	if point.TestsPerSec != 1 || point.FindingsPerSec != .5 || point.IntervalSeconds != 2 {
		t.Fatalf("invalid rates: %+v", point)
	}
	encoded, _ := json.Marshal(got)
	if strings.Contains(string(encoded), "private") || strings.Contains(string(encoded), "token") {
		t.Fatal("query retained in visualization")
	}
	// A reader must never be able to modify later persistence snapshots.
	got.Points[0].TestsTotal = 999
	got.Endpoints[0].RequestsSent = 999
	got.Latency[0].Count = 999
	*got.Latency[0].UpperBoundMs = 999
	if next := v.snapshot(); next.Points[0].TestsTotal != 0 || next.Endpoints[0].RequestsSent != 4 || next.Latency[0].Count != 0 {
		t.Fatal("snapshot aliases mutable state")
	}
	if *v.snapshot().Latency[0].UpperBoundMs != 10 {
		t.Fatal("snapshot aliases bucket boundaries")
	}
}

func TestVisualizationBoundedHistoryAndEndpointIdentities(t *testing.T) {
	now := time.Unix(100, 0).UTC()
	v := newVisualizationTracker(nil, now)
	for i := 0; i < model.MaxVisualizationEndpoints+20; i++ {
		v.exchange(model.Exchange{Request: model.RequestData{Method: "GET", Path: fmt.Sprintf("/endpoint%c%c", 'a'+i/26, 'a'+i%26)}}, replayer.ExchangeResult{RequestSent: true, StatusCode: 200}, false)
	}
	v.exchange(model.Exchange{Request: model.RequestData{Method: "GET", Path: "/" + strings.Repeat("x", 600)}}, replayer.ExchangeResult{RequestSent: true, StatusCode: 200}, false)
	for i := 1; i <= model.MaxVisualizationPoints+20; i++ {
		v.sample(now.Add(time.Duration(i) * time.Second))
	}
	got := v.snapshot()
	if len(got.Endpoints) != model.MaxVisualizationEndpoints || len(got.Points) != model.MaxVisualizationPoints || !got.EndpointsTruncated || !got.HistoryTruncated {
		t.Fatalf("bounds missing: %+v", got)
	}
	if got.RequestsSent != model.MaxVisualizationEndpoints+21 || got.Points[0].At.Equal(now) {
		t.Fatal("truncation lost aggregate totals or retained oldest point")
	}
}

func TestVisualizationConcurrentUpdatesAndFreezeExcludeReproduction(t *testing.T) {
	tk := &executionTracker{}
	now := time.Now()
	tk.beginVisualization(nil, now)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 100 {
				v := tk.visual()
				v.exchange(model.Exchange{Request: model.RequestData{Method: "GET", Path: "/items"}}, replayer.ExchangeResult{RequestSent: true, StatusCode: 200, DurationMs: 1}, true)
				v.test()
				_ = tk.snapshot()
			}
		})
	}
	wg.Wait()
	tk.freezeVisualization(now.Add(time.Second))
	before := tk.snapshot().Visualization
	if before.RequestsSent != 800 || before.TestsTotal != 800 {
		t.Fatal("concurrent updates lost")
	}
	// Registry restoration and manual reproduction only change all-traffic counters.
	data, _ := json.Marshal(tk.snapshot())
	var restored model.ExecutionStats
	if err := json.Unmarshal(data, &restored); err != nil {
		t.Fatal(err)
	}
	manual := &executionTracker{stats: restored}
	manual.request(replayer.RequestEvent{Started: true, Sent: true, Response: true})
	manual.sampleVisualization(now.Add(time.Hour))
	if manual.visual() != nil || !reflect.DeepEqual(before, manual.snapshot().Visualization) {
		t.Fatal("manual replay changed primary-run history")
	}
}

func TestCampaignVisualizationPersistsWithoutDashboardClients(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/done", http.StatusFound)
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer server.Close()
	store := &executionCampaignStore{mockCampaignStore: &mockCampaignStore{}}
	eng := NewEngine(store, &mockFindingStore{}, &mockArtifactStore{}, nil, t.TempDir(), zerolog.Nop())
	session := model.RecordingSession{ID: "seed", Entries: []model.Exchange{{Request: model.RequestData{Method: "GET", Path: "/redirect"}}, {Request: model.RequestData{Method: "GET", Path: "/plain"}}}}
	cfg := model.CampaignConfig{Target: model.TargetURL{BaseURL: server.URL}, Limits: model.CampaignLimits{Workers: 2, MaxTests: 4, RPS: 200, ReqTimeoutMs: 1000}}
	eng.runCampaign(context.Background(), "campaign", cfg, []model.RecordingSession{session}, nil, nil)
	got := store.snapshot.Visualization
	if got == nil || !got.Available || got.RequestsSent != 8 || got.TestsTotal != 4 || len(got.Points) < 2 || got.LatencySamples != 8 {
		t.Fatalf("missing final history: %+v", got)
	}
	if store.snapshot.RequestsSent != 12 {
		t.Fatal("wire requests must retain separate redirect accounting")
	}
	for _, ep := range got.Endpoints {
		if ep.RequestsSent != 4 || ep.MutationsApplied != 0 {
			t.Fatalf("unmutated preparation claims mutation coverage: %+v", ep)
		}
	}
}

func TestVisualizationFitsAuthenticatedSSEBudgetAfterJSONEscaping(t *testing.T) {
	v := newVisualizationTracker(nil, time.Now())
	for i := range model.MaxVisualizationEndpoints {
		path := "/" + strings.Repeat("&", 508) + string(rune('a'+i/26)) + string(rune('a'+i%26))
		v.exchange(model.Exchange{Request: model.RequestData{Method: strings.Repeat("&", 32), Path: path}}, replayer.ExchangeResult{RequestSent: true, StatusCode: 200}, true)
	}
	got := v.snapshot()
	if len(got.Endpoints) != model.MaxVisualizationEndpoints {
		t.Fatal("fixture did not exercise maximum endpoint count")
	}
	// HTML escaping expands legal path characters; byte limits must cover the wire JSON.
	for i := range got.Endpoints {
		got.Endpoints[i].RequestsSent = math.MaxInt64
		got.Endpoints[i].MutationsApplied = math.MaxInt64
		got.Endpoints[i].Findings = math.MaxInt64
		got.Endpoints[i].Errors = math.MaxInt64
	}
	for status := 100; status < 600; status++ {
		got.StatusCodes = append(got.StatusCodes, model.StatusCount{Status: status, Count: math.MaxInt64})
	}
	for range model.MaxVisualizationPoints {
		got.Points = append(got.Points, model.CampaignTimePoint{At: time.Now().UTC(), IntervalSeconds: math.MaxFloat64, TestsTotal: math.MaxInt64, FindingsTotal: math.MaxInt64, RequestsSent: math.MaxInt64, TestsPerSec: math.MaxFloat64, FindingsPerSec: math.MaxFloat64})
	}
	got.Points = got.Points[:model.MaxVisualizationPoints]
	data, err := json.Marshal(model.CampaignStats{Execution: model.ExecutionStats{Visualization: got}})
	if err != nil || len(data) > 1<<20-64 || len(data) <= 512<<10 {
		t.Fatalf("unexpected SSE budget: bytes=%d err=%v", len(data), err)
	}
}
