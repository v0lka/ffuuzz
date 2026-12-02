package engine

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/replayer"
	"github.com/rs/zerolog"
)

type mlOwnershipReplayFunc func(context.Context, model.RecordingSession, string, time.Duration, []model.ResponseExtractionRule) ([]model.ExchangeResult, error)

func (f mlOwnershipReplayFunc) ReplayIsolatedSession(ctx context.Context, s model.RecordingSession, base string, timeout time.Duration, rules []model.ResponseExtractionRule) ([]model.ExchangeResult, error) {
	return f(ctx, s, base, timeout, rules)
}

type mlOwnershipEmbedding struct {
	t              *testing.T
	budget         *replayer.ResponseBudget
	candidateBytes int
	scenario       string
	cancel         context.CancelFunc
	fits, scores   int
}

func (p *mlOwnershipEmbedding) Identity(context.Context) (model.EmbeddingIdentity, error) {
	return model.EmbeddingIdentity{Model: "generic-local/embedding-v1", Digest: strings.Repeat("a", 64), Dimension: 32}, nil
}

func (p *mlOwnershipEmbedding) Embed(ctx context.Context, texts []string) ([][]float64, error) {
	if len(texts) > 1 {
		p.fits++
		if p.budget.Used() <= p.candidateBytes {
			p.t.Error("controls were released before embedding fitting finished")
		}
		if p.scenario == "embedding_cancel" {
			p.cancel()
			return nil, ctx.Err()
		}
		if p.scenario == "embedding_failure" {
			return nil, errors.New("embedding fixture failed")
		}
	} else {
		p.scores++
		if used := p.budget.Used(); used != p.candidateBytes {
			p.t.Errorf("control leases survived fitting: used=%d candidate=%d", used, p.candidateBytes)
		}
	}
	vectors := make([][]float64, len(texts))
	for i := range vectors {
		vectors[i] = make([]float64, 32)
		vectors[i][0] = 1
	}
	return vectors, nil
}

// Evaluation borrows the candidate, owns controls until fitting, then retains no leases.
func TestMLRuntimeResponseLeaseOwnership(t *testing.T) {
	for _, scenario := range []string{"isolation_ready", "isolation_degenerate", "unhealthy_prefix", "replay_error", "cancelled_current", "byte_limit", "embeddings_ready", "embedding_failure", "embedding_cancel"} {
		t.Run(scenario, func(t *testing.T) {
			var requests atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/plain")
				n := requests.Add(1)
				body := "candidate"
				if r.URL.Path != "/candidate" {
					body = strings.Repeat("h", int(n%7)+1)
					if scenario == "isolation_degenerate" {
						body = "constant"
					}
					if scenario == "byte_limit" {
						body = strings.Repeat("h", 1<<20)
					}
				}
				_, _ = w.Write([]byte(body))
			}))
			defer server.Close()
			rep := replayer.New(server.Client(), zerolog.Nop())
			rep.Responses = replayer.NewResponseBudget(64 << 20)
			candidateResults, err := rep.ReplayIsolatedSession(context.Background(), model.RecordingSession{Entries: []model.Exchange{{RequestID: "candidate", Request: model.RequestData{Method: "GET", Path: "/candidate"}}}}, server.URL, time.Second, nil)
			if err != nil || len(candidateResults) != 1 || candidateResults[0].Err != nil {
				t.Fatal("candidate replay fixture failed", err)
			}
			defer model.ReleaseExchangeResults(candidateResults)
			candidateBytes := rep.Responses.Used()
			if candidateBytes == 0 {
				t.Fatal("candidate has no response memory reservation")
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			provider := &mlOwnershipEmbedding{t: t, budget: rep.Responses, candidateBytes: candidateBytes, scenario: scenario, cancel: cancel}
			cfg := model.MLConfig{MaxControlRequests: 128, Embeddings: model.EmbeddingDetectorConfig{Enabled: true}}
			if strings.HasPrefix(scenario, "isolation_") || scenario == "byte_limit" {
				cfg.IsolationForest = model.IsolationConfig{Enabled: true, TrainingSamples: 32}
			}
			if strings.HasPrefix(scenario, "isolation_") {
				cfg.Embeddings.Enabled = false
			}
			runtime := newMLRuntime(cfg, time.Minute, provider)
			control := model.RecordingSession{Entries: []model.Exchange{
				{RequestID: "setup", Request: model.RequestData{Method: "GET", Path: "/setup"}},
				{RequestID: "target", Request: model.RequestData{Method: "GET", Path: "/clean"}},
			}}
			var releases []*atomic.Int32
			calls := 0
			factory := newControlReplayFactory(rep)
			controls := controlReplayFactory(func(gate func(context.Context) error) SessionExecutor {
				delegate := factory(gate)
				return mlOwnershipReplayFunc(func(ctx context.Context, s model.RecordingSession, base string, timeout time.Duration, rules []model.ResponseExtractionRule) ([]model.ExchangeResult, error) {
					calls++
					results, err := delegate.ReplayIsolatedSession(ctx, s, base, timeout, rules)
					for i := range results {
						count := &atomic.Int32{}
						releases = append(releases, count)
						release := results[i].ReleaseResponse
						if release == nil {
							t.Fatal("control fixture has no response lease")
						}
						results[i].ReleaseResponse = func() { count.Add(1); release() }
						if scenario == "isolation_degenerate" {
							results[i].DurationMs = 0
						}
					}
					if calls == 2 {
						switch scenario {
						case "unhealthy_prefix":
							results[0].StatusCode = 500
						case "replay_error":
							err = errors.New("partial collection failure")
						case "cancelled_current":
							cancel()
						}
					}
					return results, err
				})
			})
			check := func() {
				i, e := runtime.evaluate(ctx, control, 1, candidateResults[0], server.URL, time.Second, nil, false, controls)
				if strings.HasPrefix(scenario, "isolation_") {
					want := "ready"
					if scenario == "isolation_degenerate" {
						want = "degenerate"
					}
					if i.State != want {
						t.Fatalf("isolation fitting state=%s, want %s", i.State, want)
					}
				} else {
					want := "unavailable"
					if scenario == "embeddings_ready" {
						want = "ready"
					}
					if scenario == "byte_limit" {
						want = "budget_exhausted"
					}
					if e.State != want {
						t.Fatalf("embedding fitting state=%s, want %s", e.State, want)
					}
				}
				if used := rep.Responses.Used(); used != candidateBytes {
					t.Fatalf("evaluate leaked controls or released the borrowed candidate: used=%d candidate=%d", used, candidateBytes)
				}
				for _, count := range releases {
					if count.Load() != 1 {
						t.Fatal("a control lease was not released exactly once", count.Load())
					}
				}
			}
			check()
			if scenario == "embeddings_ready" {
				before := calls
				check()
				if calls != before || provider.fits != 1 || provider.scores != 2 {
					t.Fatal("cache hit repeated fitting or retained controls")
				}
				for _, baseline := range runtime.cache {
					baseline.Isolation.ExpiresAt = time.Now().Add(-time.Second)
				}
				check()
				if provider.fits != 2 || calls != before*2 {
					t.Fatal("expired baseline was not refitted")
				}
			}
			if scenario == "unhealthy_prefix" || scenario == "replay_error" || scenario == "cancelled_current" || scenario == "byte_limit" {
				if provider.fits != 0 || provider.scores != 0 {
					t.Fatal("partial controls reached embedding inference")
				}
			}
			model.ReleaseExchangeResults(candidateResults)
			if used := rep.Responses.Used(); used != 0 {
				t.Fatal("candidate owner did not return the final reservation", used)
			}
		})
	}
}
