package engine

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"ffuuzz/internal/artifactio"
	"ffuuzz/internal/model"
	"github.com/rs/zerolog"
)

// Verify complete evidence survives concurrent replay and later publications.
func TestMutationEvidenceMatchesWireAndOriginal(t *testing.T) {
	for _, grouped := range []bool{false, true} {
		t.Run(fmt.Sprintf("grouped=%t", grouped), func(t *testing.T) {
			const count = 64
			var mu sync.Mutex
			wire := make(map[string]string)
			findings := make(map[string]model.Finding)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				mu.Lock()
				wire[r.URL.Path] = base64.StdEncoding.EncodeToString(body)
				mu.Unlock()
				w.WriteHeader(500)
				_, _ = w.Write([]byte("evidence"))
			}))
			defer server.Close()
			original := base64.StdEncoding.EncodeToString([]byte("\x00\xff" + strings.Repeat("payload ", 8192)))
			seeds := performanceSeeds(count)
			for i := range seeds {
				seeds[i].Entries[0].Request.Method = "POST"
				seeds[i].Entries[0].Request.BodyB64 = original
				seeds[i].Entries[0].Request.Headers = http.Header{"X-Probe": {"original"}}
			}
			cs := &mockCampaignStore{}
			fs := &mockFindingStore{createFn: func(_ context.Context, finding model.Finding) error {
				mu.Lock()
				findings[finding.ID] = finding
				mu.Unlock()
				return nil
			}}
			dir := t.TempDir()
			budget, err := artifactio.NewBudget(dir, 64<<20, 1000)
			if err != nil {
				t.Fatal(err)
			}
			pub := model.DefaultArtifactPipelineConfig()
			pub.Enabled = grouped
			e := NewEngine(cs, fs, &mockArtifactStore{}, nil, dir, zerolog.Nop(), WithArtifactWriter(budget.Write), WithArtifactPipeline(pub), WithArtifactBatchWriter(budget.WriteBatch))
			e.traffic = newCampaignTrafficRegistry(cs, zerolog.Nop())
			cfg := model.CampaignConfig{Target: model.TargetURL{BaseURL: server.URL}, Limits: model.CampaignLimits{Workers: 8, MaxTests: count, ReqTimeoutMs: 1000, MinTestsPerEndpoint: 1}, Mutations: model.MutationConfig{PrimitiveBody: true, Primitive: []string{"bitflip"}, Intensity: 1}, Anomaly: model.AnomalyConfig{Detect5xx: true}}
			planner, err := NewEndpointPlanner(seeds, nil, 1, 42)
			if err != nil {
				t.Fatal(err)
			}
			e.runCampaign(context.Background(), "evidence", cfg, seeds, nil, planner)
			if len(findings) != count || len(wire) != count {
				t.Fatalf("incomplete campaign: findings=%d requests=%d", len(findings), len(wire))
			}
			for id, finding := range findings {
				data, err := os.ReadFile(filepath.Join(dir, "evidence", id+".json"))
				if err != nil {
					t.Fatal(err)
				}
				var payload model.ArtifactPayload
				if err := json.Unmarshal(data, &payload); err != nil {
					t.Fatal(err)
				}
				if len(payload.Session.Entries) != 1 || payload.MutationTrace == nil || len(payload.MutationTrace.ChangesByExchange) != 1 || len(payload.MutationTrace.ChangesByExchange[0]) != 1 {
					t.Fatal("incomplete mutation evidence")
				}
				request := payload.Session.Entries[0].Request
				change := payload.MutationTrace.ChangesByExchange[0][0]
				if request.BodyB64 != wire[request.Path] || request.BodyB64 == original || change.OldValue != original || change.NewValue != request.BodyB64 || finding.MutationType != "primitive:bitflip" || len(payload.MutationOps) != 1 || payload.MutationOps[0] != finding.MutationType {
					t.Fatal("artifact, mutation trace and wire request diverged")
				}
				decoded, _ := base64.StdEncoding.DecodeString(original)
				mutated, _ := base64.StdEncoding.DecodeString(request.BodyB64)
				want := fmt.Sprintf("body: %q -> %q", truncString(string(decoded), 80), truncString(string(mutated), 80))
				if len(want) > 200 {
					want = want[:200]
				}
				if finding.MutationPayload != want {
					t.Fatal("finding preview changed")
				}
			}
			for _, seed := range seeds {
				if seed.Entries[0].Request.BodyB64 != original || seed.Entries[0].Request.Headers["X-Probe"][0] != "original" {
					t.Fatal("source recording was modified")
				}
			}
		})
	}
}
