package engine

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/ml"
	"ffuuzz/internal/model"
	"ffuuzz/internal/replayer"
	"github.com/rs/zerolog"
)

type preparationFailureEmbedding struct {
	code       string
	embedCalls int
}

func (p *preparationFailureEmbedding) Prepared() bool { return false }
func (p *preparationFailureEmbedding) Identity(ctx context.Context) (model.EmbeddingIdentity, error) {
	if err := ctx.Err(); err != nil {
		return model.EmbeddingIdentity{}, err
	}
	return model.EmbeddingIdentity{}, &ml.ProviderError{Code: p.code}
}
func (p *preparationFailureEmbedding) Embed(context.Context, []string) ([][]float64, error) {
	p.embedCalls++
	return nil, &ml.ProviderError{Code: "EMBEDDING_PROVIDER_UNAVAILABLE"}
}

func TestMLUnpreparedEmbeddingsKeepReasonWithoutTargetControls(t *testing.T) {
	for _, code := range []string{"EMBEDDING_PLATFORM_UNSUPPORTED", "EMBEDDING_MODEL_NOT_PREPARED", "EMBEDDING_PROVIDER_UNAVAILABLE", "cancelled", "deadline"} {
		t.Run(code, func(t *testing.T) {
			provider := &preparationFailureEmbedding{code: code}
			ctx := context.Background()
			want := code
			if code == "cancelled" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
				want = "ML_TIMEOUT"
			} else if code == "deadline" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithDeadline(ctx, time.Now().Add(-time.Second))
				defer cancel()
				want = "ML_TIMEOUT"
			}
			r := newMLRuntime(model.MLConfig{Embeddings: model.EmbeddingDetectorConfig{Enabled: true}}, time.Minute, provider)
			i, e := r.evaluate(ctx, model.RecordingSession{}, 0, replayer.ExchangeResult{}, "http://127.0.0.1:1", time.Second, nil, false, nil)
			stats := r.snapshot()
			if i.State != "disabled" || e.State != "unavailable" || e.ReasonCode != want || e.Score != nil || stats.Embeddings.LastReasonCode != want || stats.ControlRequests != 0 || provider.embedCalls != 0 {
				t.Fatal("unprepared embeddings lost their reason or admitted target/model work", i, e, stats)
			}
		})
	}
}

func TestUnavailableEmbeddingsDoNotDisableIsolationForest(t *testing.T) {
	transport := &preparationControlTransport{}
	provider := &preparationFailureEmbedding{code: "EMBEDDING_PLATFORM_UNSUPPORTED"}
	r := newMLRuntime(model.MLConfig{IsolationForest: model.IsolationConfig{Enabled: true, TrainingSamples: 32}, Embeddings: model.EmbeddingDetectorConfig{Enabled: true}, MaxControlRequests: 32}, time.Minute, provider)
	control := model.RecordingSession{ID: "clean", Entries: []model.Exchange{{RequestID: "target", Request: model.RequestData{Method: "GET", Path: "/clean"}}}}
	candidate := replayer.ExchangeResult{StatusCode: 200, RequestSent: true, DurationMs: 10000, TimeoutMs: 1000, RespBody: []byte(strings.Repeat("X", 10000))}
	rep := replayer.New(&http.Client{Transport: transport}, zerolog.Nop())
	i, e := r.evaluate(context.Background(), control, 0, candidate, "http://target.invalid", time.Second, nil, false, newControlReplayFactory(rep))
	if i.State != "ready" || e.State != "unavailable" || e.ReasonCode != provider.code || transport.calls.Load() != 32 || r.snapshot().ControlRequests != 32 || provider.embedCalls != 0 {
		t.Fatal("an embedding failure disabled the independent forest or changed its control budget", i, e, transport.calls.Load())
	}
}

// Exercise the replay and control accounting without an external target or listener.
type preparationControlTransport struct{ calls atomic.Int64 }

func (t *preparationControlTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	n := t.calls.Add(1)
	body := strings.Repeat("n", int(n%7)+1)
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/plain"}},
		Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body)), Request: r}, nil
}
