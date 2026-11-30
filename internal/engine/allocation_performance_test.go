package engine

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"ffuuzz/internal/artifactio"
	"ffuuzz/internal/model"
	"github.com/rs/zerolog"
)

// Exercise mutations, replay, 5xx findings and durable files on 1,000 seeds.
// SQL, confirmation/minimization and safety pacing are excluded deliberately.
func BenchmarkMutationFindingCampaign(b *testing.B) {
	for _, grouped := range []bool{false, true} {
		b.Run(fmt.Sprintf("grouped=%t", grouped), func(b *testing.B) {
			const count = 1000
			response := []byte("BENCHMARK_FAILURE " + strings.Repeat("evidence ", 128))
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write(response)
			}))
			defer server.Close()

			// Share immutable fixture strings; each operator still owns its output.
			seeds := performanceSeeds(count)
			body := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("payload ", 2048)))
			for i := range seeds {
				ex := &seeds[i].Entries[0]
				ex.Request.Method, ex.Request.BodyB64 = "POST", body
				ex.Request.Headers = http.Header{"Content-Type": {"application/octet-stream"}, "X-Probe": {"original"}}
			}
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
			as := &mockArtifactStore{createFn: func(context.Context, model.Artifact) error {
				mu.Lock()
				written++
				mu.Unlock()
				return nil
			}}
			pub := model.DefaultArtifactPipelineConfig()
			pub.Enabled = grouped
			e := NewEngine(cs, fs, as, nil, dir, zerolog.Nop(), WithArtifactWriter(budget.Write), WithArtifactPipeline(pub))
			if grouped {
				e.artifactBatchWriter = budget.WriteBatch
			}
			e.traffic = newCampaignTrafficRegistry(cs, zerolog.Nop())
			cfg := model.CampaignConfig{
				Target:    model.TargetURL{BaseURL: server.URL},
				Limits:    model.CampaignLimits{Workers: 8, MaxTests: count, ReqTimeoutMs: 1000, MinTestsPerEndpoint: 1},
				Mutations: model.MutationConfig{PrimitiveBody: true, Primitive: []string{"bitflip"}, Intensity: 1},
				Anomaly:   model.AnomalyConfig{Detect5xx: true},
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				b.StopTimer()
				planner, err := NewEndpointPlanner(seeds, nil, 1, 42)
				if err != nil {
					b.Fatal(err)
				}
				id := fmt.Sprintf("mutation-benchmark-%d", i)
				b.StartTimer()
				e.runCampaign(context.Background(), id, cfg, seeds, nil, planner)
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
		})
	}
}
