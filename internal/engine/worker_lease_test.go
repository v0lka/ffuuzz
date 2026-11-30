package engine

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/rs/zerolog"

	"ffuuzz/internal/anomaly"
	"ffuuzz/internal/corpus"
	"ffuuzz/internal/model"
	"ffuuzz/internal/replayer"
	"ffuuzz/internal/triage"
)

// Released corpus memory may be reused immediately by another task.
type recyclingCorpusSource struct {
	corpus.MemorySource
	released chan struct{}
}

func (s *recyclingCorpusSource) Borrow(ctx context.Context, index int) (model.RecordingSession, func(), error) {
	session, release, err := s.MemorySource.Borrow(ctx, index)
	if err != nil {
		return session, release, err
	}
	return session, func() {
		session.Entries[0].Request.Headers["X-Lease"][0] = "recycled"
		session.Entries[0].Request.BodyB64 = "recycled"
		release()
		close(s.released)
	}, nil
}

// Splitting preparation and publication must retain evidence beyond a corpus lease.
func TestWorkerSnapshotsEvidenceBeforeCorpusLeaseRelease(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer target.Close()
	original := base64.StdEncoding.EncodeToString([]byte("original"))
	source := &recyclingCorpusSource{
		MemorySource: corpus.MemorySource{Sessions: []model.RecordingSession{{ID: "seed", Entries: []model.Exchange{{
			RequestID: "target", Request: model.RequestData{Method: "POST", Path: "/item", BodyB64: original,
				Headers: map[string][]string{"X-Lease": {"borrowed"}}},
		}}}}},
		released: make(chan struct{}),
	}
	created := 0
	findings := &mockFindingStore{createFn: func(_ context.Context, _ model.Finding) error {
		select {
		case <-source.released:
			t.Error("corpus lease ended before finding verification and insertion")
		default:
		}
		created++
		return nil
	}}

	// Delay the publisher until borrowed request storage has been recycled.
	var payload model.ArtifactPayload
	publication := newArtifactPipeline(model.DefaultArtifactPipelineConfig(), func(ctx context.Context, _ string, data []byte) error {
		select {
		case <-source.released:
			return json.Unmarshal(data, &payload)
		case <-ctx.Done():
			return ctx.Err()
		}
	}, nil, nil)
	t.Cleanup(publication.CloseAndWait)
	cfg := model.AnomalyConfig{Detect5xx: true}
	w := NewWorker(WorkerConfig{Source: source, CampaignID: "campaign", BaseURL: target.URL,
		Pipeline: newCampaignPipeline(model.MutationConfig{PrimitiveBody: true, Primitive: []string{"bitflip"}, Intensity: 1}),
		Replayer: replayer.New(nil, zerolog.Nop()), Detector: anomaly.NewMultiDetector(cfg, zerolog.Nop()),
		Triager: triage.NewTriager(), Findings: findings, Campaigns: &mockCampaignStore{},
		AnomalyCfg: cfg, ReqTimeoutMs: 1000, publication: publication, Logger: zerolog.Nop(),
	})
	w.processTask(context.Background(), SeedTask{MutationSeed: 42})
	publication.CloseAndWait()
	if created != 1 || publication.Stats().Published != 1 || len(payload.Session.Entries) != 1 {
		t.Fatalf("evidence lost across lease release: created=%d, stats=%+v", created, publication.Stats())
	}
	request := payload.Session.Entries[0].Request
	if request.Headers["X-Lease"][0] != "borrowed" || request.BodyB64 == original || request.BodyB64 == "recycled" {
		t.Fatal("queued artifact retained recycled corpus memory")
	}
	if payload.MutationTrace == nil || len(payload.MutationTrace.ChangesByExchange) != 1 || len(payload.MutationTrace.ChangesByExchange[0]) != 1 {
		t.Fatal("mutation trace lost across preparation and publication")
	}
	change := payload.MutationTrace.ChangesByExchange[0][0]
	if change.OldValue != original || change.NewValue != request.BodyB64 {
		t.Fatal("mutation attribution diverged from the frozen request")
	}
}
