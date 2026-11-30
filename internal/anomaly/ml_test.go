package anomaly

import (
	"context"
	"errors"
	"math"
	"net/http"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/ml"
	"ffuuzz/internal/model"
	"ffuuzz/internal/replayer"
)

type mlTestProvider struct {
	id    model.EmbeddingIdentity
	err   error
	embed func([]string) [][]float64
}

func (p *mlTestProvider) Identity(context.Context) (model.EmbeddingIdentity, error) {
	return p.id, p.err
}
func (p *mlTestProvider) Embed(_ context.Context, texts []string) ([][]float64, error) {
	if p.err != nil {
		return nil, p.err
	}
	if p.embed != nil {
		return p.embed(texts), nil
	}
	out := make([][]float64, len(texts))
	for i, s := range texts {
		v := make([]float64, p.id.Dimension)
		v[0] = 1
		if s == "different" {
			v[0] = 0
			v[1] = 1
		}
		out[i] = v
	}
	return out, nil
}
func healthyMLControls(n int) []replayer.ExchangeResult {
	out := make([]replayer.ExchangeResult, n)
	for i := range out {
		out[i] = replayer.ExchangeResult{RequestSent: true, StatusCode: 200, DurationMs: int64(10 + i%9), TimeoutMs: 1000, RespHeaders: http.Header{"Content-Type": {"text/plain"}}, RespBody: []byte(strings.Repeat("normal", 1+i%7))}
	}
	return out
}
func TestMLBaselineOnlyFitsFreshCompleteControls(t *testing.T) {
	for _, scenario := range []string{"ready", "insufficient", "degenerate", "truncated", "unhealthy", "cancelled"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			controls := healthyMLControls(32)
			want := "ready"
			switch scenario {
			case "insufficient":
				controls = controls[:3]
				want = "insufficient_data"
			case "degenerate":
				for i := range controls {
					controls[i] = controls[0]
				}
				want = "degenerate"
			case "truncated":
				controls[4].BodyTruncated = true
				want = "truncated"
			case "unhealthy":
				controls[4].StatusCode = 500
				want = "unavailable"
			case "cancelled":
				cancel()
				want = "unavailable"
			}
			b := FitMLBaseline(ctx, controls, model.MLConfig{IsolationForest: model.IsolationConfig{Enabled: true, TrainingSamples: 32, Threshold: .5}}, strings.Repeat("a", 64), time.Now(), time.Minute, nil)
			r := healthyMLControls(1)[0]
			r.DurationMs = 100000
			r.RespBody = make([]byte, 100000)
			i, e := b.Score(ctx, r, nil)
			if i.State != want || e.State != "disabled" || want != "ready" && i.Score != nil {
				t.Fatal(i, e)
			}
			if want == "ready" {
				if i.Score == nil || *i.Score < 0 || *i.Score > 1 || model.SafeMLScore(&i) == nil {
					t.Fatal("outlier/provenance absent", i)
				}
				normal, _ := b.Score(ctx, controls[10], nil)
				if normal.Score == nil || *normal.Score >= *i.Score {
					t.Fatal("normal score exceeds outlier")
				}
			}
		})
	}
}
func TestMLTextEmbeddingAndIdentityFailureStates(t *testing.T) {
	for _, scenario := range []string{"ready", "missing_provider", "missing", "truncated", "binary", "encoded", "charset", "vector", "count", "changed_model", "timeout", "expired"} {
		t.Run(scenario, func(t *testing.T) {
			p := &mlTestProvider{id: model.EmbeddingIdentity{Model: "test:latest", Digest: strings.Repeat("b", 64), Dimension: 32}}
			controls := healthyMLControls(3)
			cfg := model.MLConfig{Embeddings: model.EmbeddingDetectorConfig{Enabled: true}}
			var provider ml.EmbeddingProvider = p
			if scenario == "missing_provider" {
				provider = nil
			}
			b := FitMLBaseline(context.Background(), controls, cfg, strings.Repeat("a", 64), time.Now(), time.Minute, provider)
			r := controls[0]
			r.RespBody = []byte("different")
			want := "ready"
			switch scenario {
			case "missing_provider":
				want = "unavailable"
			case "missing":
				r.RespBody = nil
				want = "missing"
			case "truncated":
				r.BodyTruncated = true
				want = "truncated"
			case "binary":
				r.RespBody = []byte{0xff}
				want = "unsupported"
			case "encoded":
				r.RespHeaders = http.Header{"Content-Type": {"text/plain"}, "Content-Encoding": {"gzip"}}
				want = "unsupported"
			case "charset":
				r.RespHeaders = http.Header{"Content-Type": {"text/plain; charset=windows-1251"}}
				want = "unsupported"
			case "vector":
				p.embed = func([]string) [][]float64 { return [][]float64{make([]float64, 32)} }
				want = "unavailable"
			case "count":
				p.embed = func([]string) [][]float64 { return nil }
				want = "unavailable"
			case "changed_model":
				p.id.Digest = strings.Repeat("c", 64)
				want = "unavailable"
			case "timeout":
				p.err = context.DeadlineExceeded
				want = "unavailable"
			case "expired":
				b.Embedding.ExpiresAt = time.Now().Add(-time.Second)
				want = "expired"
			}
			i, e := b.Score(context.Background(), r, provider)
			if i.State != "disabled" || e.State != want || want != "ready" && e.Score != nil {
				t.Fatal(i, e)
			}
			if want == "ready" && (e.Score == nil || math.Abs(*e.Score-1) > 1e-9 || model.SafeMLScore(&e) == nil) {
				t.Fatal("distance/provenance invalid", e)
			}
		})
	}
}
func TestEmbeddingBaselineRejectsUnboundedOrMalformedVectors(t *testing.T) {
	for _, bad := range []float64{0, math.NaN(), math.Inf(1), 1e10} {
		v := make([]float64, 32)
		v[0] = bad
		if _, err := ml.NormalizeEmbedding(v, 32); !errors.Is(err, ml.ErrInvalidVector) {
			t.Fatal("invalid vector accepted", bad)
		}
	}
}
