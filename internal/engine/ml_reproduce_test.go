package engine

import (
	"context"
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

type reproductionMLProvider struct {
	changed  bool
	distance float64
}

func (p *reproductionMLProvider) Identity(context.Context) (model.EmbeddingIdentity, error) {
	d := strings.Repeat("a", 64)
	if p.changed {
		d = strings.Repeat("b", 64)
	}
	return model.EmbeddingIdentity{Model: "test:latest", Digest: d, Dimension: 32}, nil
}
func (p *reproductionMLProvider) Embed(_ context.Context, texts []string) ([][]float64, error) {
	out := make([][]float64, len(texts))
	for i, s := range texts {
		v := make([]float64, 32)
		v[0] = 1
		if s == "candidate" {
			if p.distance > .9 {
				v[0] = 0
				v[1] = 1
			} else {
				v[0] = .6
				v[1] = .8
			}
		}
		out[i] = v
	}
	return out, nil
}

func TestMLReproductionPinsConditionWithoutFormalPromotion(t *testing.T) {
	for _, scenario := range []string{"reproduced", "saved_threshold", "changed_model", "bad_scope", "bad_seed", "twenty_runs"} {
		t.Run(scenario, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/plain")
				s := "clean"
				if r.URL.RawQuery != "" {
					s = "candidate"
				}
				_, _ = w.Write([]byte(s))
			}))
			defer server.Close()
			control := model.RecordingSession{Entries: []model.Exchange{{RequestID: "target", Request: model.RequestData{Method: "GET", Path: "/target"}}}}
			cfg, _ := model.ResolveMLConfig(model.MLConfig{Embeddings: model.EmbeddingDetectorConfig{Enabled: true}})
			scope, _ := anomaly.BaselineRequestKey(anomaly.BaselineScope{Session: control, ExchangeIndex: 0, TargetURL: server.URL, TimeoutMs: 1000, MaxAgeSeconds: 60})
			value := 1.0
			score := model.MLScore{Detector: "embeddings", State: "ready", Score: &value, Threshold: .25, AlgorithmVersion: ml.EmbeddingVersion, FeatureSchemaVersion: 1, Samples: 3, ScopeSHA256: scope, InputSHA256: strings.Repeat("c", 64), MeasuredAt: time.Now(), ExpiresAt: time.Now().Add(time.Minute), Model: "test:latest", ModelDigest: strings.Repeat("a", 64), Dimension: 32}
			p := &reproductionMLProvider{distance: 1}
			runs := 3
			want := "CONFIRMED"
			switch scenario {
			case "saved_threshold":
				score.Threshold = .8
				p.distance = .4
				want = "NOT_REPRODUCED"
			case "changed_model":
				p.changed = true
				want = "FAILED"
			case "bad_scope":
				score.ScopeSHA256 = strings.Repeat("f", 64)
				want = "FAILED"
			case "bad_seed":
				bad := int64(-1)
				cfg.IsolationForest.Seed = &bad
				want = "FAILED"
			case "twenty_runs":
				runs = 20
			}
			candidate := control
			candidate.Entries = append([]model.Exchange(nil), control.Entries...)
			candidate.Entries[0].Request.Query = "mutant=1"
			index := 0
			payload := model.ArtifactPayload{FindingID: "finding", CampaignID: "campaign", Target: model.TargetURL{BaseURL: server.URL}, Session: candidate, MatchedExchangeIndex: &index, FailureCriterion: model.FailureCriterion{Type: model.FindingEmbedding, TimeoutMs: 1000}, ML: &model.MLCriterion{Config: cfg, Control: control, ControlIndex: 0, MaxAgeSeconds: 60, Score: score}}
			status := ""
			fs := &mockReproduceFindingStore{setReproduceStatusFn: func(_ context.Context, _, s string) error { status = s; return nil }, updateStatusFn: func(context.Context, string, model.FindingStatus) error { t.Fatal("formal status changed"); return nil }}
			w := NewReproduceWorker(fs, &mockReproduceArtifactStore{}, t.TempDir(), zerolog.Nop())
			w.embeddings = p
			job := &reproductionJob{ReproduceWorker: w, attempt: model.ReproductionAttempt{Status: model.ReproduceFailed}}
			job.reproduceML(context.Background(), &model.Finding{ID: "finding", CampaignID: "campaign", Type: model.FindingEmbedding, Status: model.FindingUnconfirmed}, payload, replayer.New(server.Client(), zerolog.Nop()), time.Second, runs)
			status = string(job.attempt.Status)
			if status != want {
				t.Fatal("unexpected reproduction", status, want)
			}
		})
	}
}
