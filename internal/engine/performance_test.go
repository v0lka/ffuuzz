package engine

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"ffuuzz/internal/anomaly"
	"ffuuzz/internal/artifactio"
	"ffuuzz/internal/model"
	"ffuuzz/internal/replayer"
	"github.com/rs/zerolog"
)

// Real local HTTP and durable files, in-memory stores: isolates evidence
// serialization/publication overhead. No confirmation/minimization or SQL
// latency is modelled, and safety pacing is excluded from this benchmark.
func BenchmarkFindingHeavyCampaign(b *testing.B) {
	for _, mode := range []struct{ async, batch bool }{{false, false}, {true, false}, {true, true}} {
		b.Run(fmt.Sprintf("async=%t/batch=%t", mode.async, mode.batch), func(b *testing.B) { benchmarkFindingHeavyCampaign(b, mode.async, mode.batch) })
	}
}

func benchmarkFindingHeavyCampaign(b *testing.B, enabled, batch bool) {
	const count = 128
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(500)
		_, _ = w.Write([]byte(strings.Repeat("failure ", 1024)))
	}))
	defer server.Close()
	seeds := performanceSeeds(count)
	dir := b.TempDir()
	budget, err := artifactio.NewBudget(dir, 1<<30, 20000)
	if err != nil {
		b.Fatal(err)
	}
	var mu sync.Mutex
	seen := make(map[string]bool)
	created, written := 0, 0
	cs := &mockCampaignStore{}
	fs := &mockFindingStore{
		existsBySignatureFn: func(_ context.Context, campaign, signature string) (bool, error) {
			mu.Lock()
			defer mu.Unlock()
			return seen[campaign+signature], nil
		},
		createFn: func(_ context.Context, f model.Finding) error {
			mu.Lock()
			defer mu.Unlock()
			seen[f.CampaignID+f.Signature] = true
			created++
			return nil
		},
	}
	as := &mockArtifactStore{createFn: func(context.Context, model.Artifact) error { mu.Lock(); written++; mu.Unlock(); return nil }}
	pubCfg := model.DefaultArtifactPipelineConfig()
	pubCfg.Enabled = enabled
	e := NewEngine(cs, fs, as, nil, dir, zerolog.Nop(), WithArtifactWriter(budget.Write), WithArtifactPipeline(pubCfg))
	if batch {
		e.artifactBatchWriter = budget.WriteBatch
	}
	e.traffic = newCampaignTrafficRegistry(cs, zerolog.Nop())
	cfg := model.CampaignConfig{Target: model.TargetURL{BaseURL: server.URL}, Limits: model.CampaignLimits{Workers: 8, MaxTests: count, ReqTimeoutMs: 1000, MinTestsPerEndpoint: 1}, Anomaly: model.AnomalyConfig{Detect5xx: true}}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		p, err := NewEndpointPlanner(seeds, nil, 1, 42)
		if err != nil {
			b.Fatal(err)
		}
		id := fmt.Sprintf("finding-benchmark-%d", i)
		b.StartTimer()
		e.runCampaign(context.Background(), id, cfg, seeds, nil, p)
		b.StopTimer()
		mu.Lock()
		actualCreated, actualWritten := created, written
		mu.Unlock()
		if actualCreated != (i+1)*count || actualWritten != actualCreated {
			b.Fatalf("lost evidence: findings=%d artifacts=%d", actualCreated, actualWritten)
		}
		b.StartTimer()
	}
	b.ReportMetric(float64(b.N*count)/b.Elapsed().Seconds(), "findings/s")
}

func performanceSeeds(n int) []model.RecordingSession {
	seeds := make([]model.RecordingSession, n)
	for i := range seeds {
		seeds[i] = model.RecordingSession{ID: fmt.Sprintf("seed-%d", i), Entries: []model.Exchange{{Request: model.RequestData{Method: "GET", Path: fmt.Sprintf("/endpoint-%x", i)}}}}
	}
	return seeds
}

// A synthetic healthy HTTP target isolates scheduling/replay throughput.
// Stores are in-memory and detectors are disabled; this is not a claim about
// finding-heavy campaigns, triage, or production-target throughput. Pacing is
// excluded deliberately so a safety ceiling does not conceal CPU bottlenecks.
func BenchmarkCampaignThroughput(b *testing.B) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	defer server.Close()
	for _, size := range []int{1000, 10000} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			seeds := performanceSeeds(size)
			cs := &mockCampaignStore{}
			e := NewEngine(cs, &mockFindingStore{}, &mockArtifactStore{}, nil, b.TempDir(), zerolog.Nop())
			e.traffic = newCampaignTrafficRegistry(cs, zerolog.Nop())
			cfg := model.CampaignConfig{Target: model.TargetURL{BaseURL: server.URL}, Limits: model.CampaignLimits{Workers: 8, MaxTests: 128, ReqTimeoutMs: 1000}}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				b.StopTimer()
				p, err := NewEndpointPlanner(seeds, nil, 0, 42)
				if err != nil {
					b.Fatal(err)
				}
				b.StartTimer()
				e.runCampaign(context.Background(), "benchmark", cfg, seeds, nil, p)
			}
			b.ReportMetric(float64(b.N*128)/b.Elapsed().Seconds(), "requests/s")
		})
	}
}

func BenchmarkArtifactWrite(b *testing.B) {
	dir := b.TempDir()
	w := NewWorker(WorkerConfig{CampaignID: "benchmark", ArtifactDir: dir, Artifacts: &mockArtifactStore{}, Logger: zerolog.Nop()})
	session := performanceSeeds(1)[0]
	session.Entries[0].Response.BodyB64 = base64.StdEncoding.EncodeToString([]byte(strings.Repeat("response", 8192)))
	hit := anomaly.AnomalyHit{Type: model.FindingRegexMatch, HitExchangeIndex: 0}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := w.evidenceForTest().writeArtifact(context.Background(), "finding", session, hit, 42, nil); err != nil {
			b.Fatal(err)
		}
	}
	b.StopTimer()
	data, err := os.ReadFile(filepath.Join(dir, "benchmark", "finding.json"))
	if err != nil {
		b.Fatal(err)
	}
	b.ReportMetric(float64(len(data)), "artifact-bytes")
}

// Warm every endpoint before measuring the steady-state UCB scan. Corpus size
// is independent of the benchmark iteration count, including under profiling.
func BenchmarkEndpointPlanner(b *testing.B) {
	for _, size := range []int{1000, 10000} {
		for _, floor := range []int{0, 1000000000} {
			b.Run(fmt.Sprintf("sessions=%d/floor=%d", size, floor), func(b *testing.B) {
				p, err := NewEndpointPlanner(performanceSeeds(size), nil, floor, 42)
				if err != nil {
					b.Fatal(err)
				}
				for range size {
					p.Pick()
				}
				b.ReportAllocs()
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					p.Pick()
				}
			})
		}
	}
}

func BenchmarkReplayKeepAlive(b *testing.B) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	defer server.Close()
	r := replayer.New(nil, zerolog.Nop())
	ex := model.Exchange{Request: model.RequestData{Method: "GET", Path: "/"}}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if got := r.ReplayExchange(context.Background(), ex, server.URL, nil); got.Err != nil || got.StatusCode != http.StatusNoContent {
			b.Fatalf("replay failed: %+v", got)
		}
	}
}
