package engine

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/anomaly"
	"ffuuzz/internal/ml"
	"ffuuzz/internal/model"
	"ffuuzz/internal/replayer"
	"github.com/rs/zerolog"
)

type reproductionLeaseProvider struct {
	reproductionMLProvider
	t              *testing.T
	budget         *replayer.ResponseBudget
	scenario       string
	cancel         context.CancelFunc
	scores         int
	candidateBytes int
}

func (p *reproductionLeaseProvider) Embed(ctx context.Context, texts []string) ([][]float64, error) {
	if p.scenario == "embedding_cancel" {
		p.cancel()
		return nil, ctx.Err()
	}
	if p.scenario == "embedding_failure" {
		return nil, errors.New("embedding fitting failed")
	}
	if len(texts) == 1 {
		p.scores++
		if used := p.budget.Used(); p.candidateBytes <= 0 || used != p.candidateBytes {
			p.t.Errorf("a previous attempt or prefix still owns response memory: %d", used)
		}
	}
	return p.reproductionMLProvider.Embed(ctx, texts)
}

// A tight real budget catches releases deferred until the entire run loop ends.
func TestMLReproductionReleasesEveryAttemptAndFailure(t *testing.T) {
	for _, scenario := range []string{"twenty_attempts", "prefix_failure", "candidate_transport_error", "cancelled_candidate", "embedding_failure", "embedding_cancel", "bad_scope_after_fit"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/plain")
				if scenario == "prefix_failure" && r.URL.Path == "/setup" {
					w.WriteHeader(503)
				}
				body := "clean"
				if r.URL.RawQuery != "" {
					body = "candidate"
					if scenario == "candidate_transport_error" {
						conn, _, err := w.(http.Hijacker).Hijack()
						if err == nil {
							_ = conn.Close()
						}
						return
					}
					if scenario == "cancelled_candidate" {
						cancel()
					}
				}
				_, _ = w.Write([]byte(body))
			}))
			defer server.Close()
			rep := replayer.New(server.Client(), zerolog.Nop())
			rep.Responses = replayer.NewResponseBudget(6 * 4096)
			control := model.RecordingSession{Entries: []model.Exchange{
				{RequestID: "setup", Request: model.RequestData{Method: "GET", Path: "/setup"}},
				{RequestID: "target", Request: model.RequestData{Method: "GET", Path: "/target"}},
			}}
			candidate := control
			candidate.Entries = append([]model.Exchange(nil), control.Entries...)
			candidate.Entries[1].Request.Query = "mutant=1"
			if scenario == "prefix_failure" {
				candidate.Entries[0].ReplayState = &model.ReplayState{StopOnFailure: true}
			}
			cfg, _ := model.ResolveMLConfig(model.MLConfig{Embeddings: model.EmbeddingDetectorConfig{Enabled: true}})
			scope, _ := anomaly.BaselineRequestKey(anomaly.BaselineScope{Session: control, ExchangeIndex: 1, TargetURL: server.URL, TimeoutMs: 1000, MaxAgeSeconds: 60})
			if scenario == "bad_scope_after_fit" {
				scope = strings.Repeat("f", 64)
			}
			value := 1.0
			score := model.MLScore{Detector: "embeddings", State: "ready", Score: &value, Threshold: .25,
				AlgorithmVersion: ml.EmbeddingVersion, FeatureSchemaVersion: 1, Samples: 3,
				ScopeSHA256: scope, InputSHA256: strings.Repeat("c", 64), MeasuredAt: time.Now(),
				ExpiresAt: time.Now().Add(time.Minute), Model: "test:latest", ModelDigest: strings.Repeat("a", 64), Dimension: 32}
			index := 1
			payload := model.ArtifactPayload{FindingID: "finding", CampaignID: "campaign", Target: model.TargetURL{BaseURL: server.URL}, Session: candidate,
				MatchedExchangeIndex: &index, FailureCriterion: model.FailureCriterion{Type: model.FindingEmbedding, TimeoutMs: 1000},
				ML: &model.MLCriterion{Config: cfg, Control: control, ControlIndex: index, MaxAgeSeconds: 60, Score: score}}
			provider := &reproductionLeaseProvider{reproductionMLProvider: reproductionMLProvider{distance: 1}, t: t, budget: rep.Responses, scenario: scenario, cancel: cancel}
			// Observe the full candidate lease without retaining its response or prefix.
			rep.Traffic = &replayer.TrafficPolicy{Completed: func(result model.ExchangeResult) {
				if result.Exchange.Request.Query != "" {
					provider.candidateBytes = result.RetainedResponseBytes()
				}
			}}
			worker := NewReproduceWorker(&mockReproduceFindingStore{updateStatusFn: func(context.Context, string, model.FindingStatus) error {
				t.Error("ML reproduction changed a formal verdict")
				return nil
			}}, &mockReproduceArtifactStore{}, t.TempDir(), zerolog.Nop())
			worker.embeddings = provider
			job := &reproductionJob{ReproduceWorker: worker, attempt: model.ReproductionAttempt{Status: model.ReproduceFailed}}
			job.reproduceML(ctx, &model.Finding{ID: "finding", CampaignID: "campaign", Type: model.FindingEmbedding, Status: model.FindingUnconfirmed}, payload, rep, time.Second, 20)
			want := model.ReproduceFailed
			if scenario == "twenty_attempts" {
				want = model.ReproduceConfirmed
				if provider.scores != 20 {
					t.Fatal("not all attempts completed within the bounded memory budget", provider.scores)
				}
			}
			if job.attempt.Status != want {
				t.Fatalf("reproduction status=%s, want %s", job.attempt.Status, want)
			}
			if used := rep.Responses.Used(); used != 0 {
				t.Fatalf("ML reproduction leaked %d bytes", used)
			}
		})
	}
}
