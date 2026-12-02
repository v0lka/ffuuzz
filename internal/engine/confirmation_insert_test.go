package engine

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/rs/zerolog"

	"ffuuzz/internal/anomaly"
	"ffuuzz/internal/model"
	"ffuuzz/internal/mutate"
	"ffuuzz/internal/replayer"
	"ffuuzz/internal/triage"
)

type confirmationPublicationStore struct {
	*mockFindingStore
	check func(model.Finding, model.Artifact) error
}

func (s confirmationPublicationStore) CreateWithArtifact(_ context.Context, f model.Finding, a model.Artifact) error {
	return s.check(f, a)
}

// A status-write failure must not leave a reserved confirmed signature UNCONFIRMED.
func TestControlledConfirmationIsCompleteAtInitialInsert(t *testing.T) {
	for _, mode := range []string{"legacy", "atomic_receipt", "batched_receipt"} {
		t.Run(mode, func(t *testing.T) {
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("X-Probe") == "" {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				w.WriteHeader(http.StatusOK)
			}))
			defer target.Close()
			var inserts, statusWrites atomic.Int32
			check := func(f model.Finding, a model.Artifact) error {
				inserts.Add(1)
				evidence := f.Details.ServerErrorEvidence
				if f.Status != model.FindingConfirmed || f.ConfirmedAt == nil || f.ConfirmedAt.Before(f.CreatedAt) || f.Reproducibility != 1 || evidence == nil || evidence.Verdict != "confirmed" {
					t.Errorf("initial insert contains incomplete confirmation: %+v", f)
				}
				if mode != "legacy" && (a.FindingID != f.ID || a.State != "PENDING") {
					t.Error("confirmation and pending evidence receipt were separated", a)
				}
				return nil
			}
			store := &mockFindingStore{
				createFn: func(_ context.Context, f model.Finding) error { return check(f, model.Artifact{}) },
				updateStatusFn: func(context.Context, string, model.FindingStatus) error {
					statusWrites.Add(1)
					return errors.New("second status write unavailable")
				},
			}
			var findings FindingStore = store
			if mode == "atomic_receipt" {
				findings = confirmationPublicationStore{store, check}
			}
			cfg := model.AnomalyConfig{Detect5xx: true}
			workerCfg := WorkerConfig{CampaignID: "confirmation", BaseURL: target.URL,
				Pipeline: mutate.NewPipeline(model.MutationConfig{Headers: true, Header: []string{"remove"}, Intensity: 1}, mutate.PipelineResources{}),
				Detector: anomaly.NewMultiDetector(cfg, zerolog.Nop()), AnomalyCfg: cfg,
				Triager: triage.NewTriager(), Replayer: replayer.New(nil, zerolog.Nop()), Findings: findings,
				Campaigns: &mockCampaignStore{}, Artifacts: &mockArtifactStore{}, Logger: zerolog.Nop(),
				ReqTimeoutMs: 1000, TriageCfg: model.TriageConfig{ConfirmRuns: 3},
				ArtifactWriter: func(context.Context, string, []byte) error { return nil },
			}
			if mode == "batched_receipt" {
				workerCfg.findingBatch = newFindingBatcher(testFindingBatchStore(func(_ context.Context, fs []model.Finding, as []model.Artifact) []error {
					errs := make([]error, len(fs))
					for i := range fs {
						errs[i] = check(fs[i], as[i])
					}
					return errs
				}))
				t.Cleanup(workerCfg.findingBatch.CloseAndWait)
			}
			rep := workerCfg.Replayer.(*replayer.Replayer)
			worker := NewWorker(workerCfg)
			worker.processTask(context.Background(), SeedTask{MutationSeed: 7, Session: model.RecordingSession{ID: "seed", Entries: []model.Exchange{{
				RequestID: "probe", Request: model.RequestData{Method: "GET", Path: "/target", Headers: http.Header{"X-Probe": {"normal"}}},
			}}}})
			if rep.Responses.Used() != 0 {
				t.Fatal("confirmation leaked replay memory", rep.Responses.Used())
			}
			if inserts.Load() != 1 || statusWrites.Load() != 0 {
				t.Fatalf("confirmation required a second write: inserts=%d status_writes=%d", inserts.Load(), statusWrites.Load())
			}
		})
	}
}
