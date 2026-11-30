package engine

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"ffuuzz/internal/anomaly"
	"ffuuzz/internal/model"
	"ffuuzz/internal/triage"
	"github.com/rs/zerolog"
)

// A failed additive write is surfaced once, without an unsafe blind retry.
func TestCounterFailureFailsCampaign(t *testing.T) {
	cause := errors.New("counter commit uncertain")
	calls := 0
	var final model.CampaignStatus
	store := &mockCampaignStore{incrementTestsFn: func(ctx context.Context, _ string, _ int) error {
		calls++
		if ctx.Err() != nil {
			t.Error("accepted work lost its persistence window")
		}
		return cause
	}, updateStatusFn: func(_ context.Context, _ string, _, next model.CampaignStatus) (bool, error) {
		final = next
		return true, nil
	}}
	e := NewEngine(store, &mockFindingStore{}, &mockArtifactStore{}, nil, t.TempDir(), zerolog.Nop())
	cfg := model.CampaignConfig{Limits: model.CampaignLimits{Workers: 1, MaxTests: 1, ReqTimeoutMs: 1000}}
	seed := model.RecordingSession{Entries: []model.Exchange{{Request: model.RequestData{Method: "GET", BodyTruncated: true}}}}
	e.runCampaign(context.Background(), "campaign", cfg, []model.RecordingSession{seed}, nil, nil)
	if final != model.CampaignFailed || calls != 1 {
		t.Fatal(final, calls)
	}
}

// Finding publication owns its aggregate transaction; workers never add the count again.
func TestFindingPublicationDoesNotWriteSeparateCounter(t *testing.T) {
	cause := errors.New("counter write failed")
	failed, published := 0, 0
	w := NewWorker(WorkerConfig{CampaignID: "campaign", ArtifactDir: t.TempDir(), Logger: zerolog.Nop(), Triager: triage.NewTriager(),
		Findings: &mockFindingStore{}, Artifacts: &mockArtifactStore{publicationFn: func(context.Context, model.Artifact) error { published++; return nil }},
		Campaigns: &mockCampaignStore{incrementTestsFn: func(context.Context, string, int) error { return cause }},
		OnPersistenceError: func(err error) {
			failed++
			if !errors.Is(err, cause) {
				t.Error(err)
			}
		},
	})
	err := w.processorForTest().handleHit(context.Background(), anomaly.AnomalyHit{Type: model.FindingRegexMatch}, model.RecordingSession{}, nil, "/", 1, nil)
	if err != nil || failed != 0 || published != 1 {
		t.Fatal(err, failed, published)
	}
}

// Final snapshot errors reach the campaign result instead of remaining log-only.
func TestFinalSnapshotFailureFailsCampaign(t *testing.T) {
	var final model.CampaignStatus
	calls := 0
	store := &registryStore{mockCampaignStore: &mockCampaignStore{updateStatusFn: func(_ context.Context, _ string, _, next model.CampaignStatus) (bool, error) {
		final = next
		return true, nil
	}},
		write: func(context.Context, string, model.ExecutionStats) error {
			calls++
			return errors.New("snapshot failed")
		}}
	e := NewEngine(store, &mockFindingStore{}, &mockArtifactStore{}, nil, t.TempDir(), zerolog.Nop())
	cfg := model.CampaignConfig{Limits: model.CampaignLimits{Workers: 1, MaxTests: 1, ReqTimeoutMs: 1000}}
	seed := model.RecordingSession{Entries: []model.Exchange{{Request: model.RequestData{Method: "GET", BodyTruncated: true}}}}
	e.runCampaign(context.Background(), "campaign", cfg, []model.RecordingSession{seed}, nil, nil)
	if final != model.CampaignFailed || calls != 2 {
		t.Fatal(final, calls)
	}
}

// Concurrent cleanup callers receive the same failure after exactly one final write.
func TestFinalSnapshotFailureIsStableAcrossCallers(t *testing.T) {
	cause := errors.New("snapshot acknowledgement missing")
	var writes atomic.Int32
	store := registryStore{mockCampaignStore: &mockCampaignStore{}, write: func(context.Context, string, model.ExecutionStats) error { writes.Add(1); return cause }}
	finish := persistExecutionStats(store, "campaign", &executionTracker{}, zerolog.Nop())
	var callers sync.WaitGroup
	for range 16 {
		callers.Go(func() {
			if err := finish(); !errors.Is(err, cause) {
				t.Error(err)
			}
		})
	}
	callers.Wait()
	if writes.Load() != 1 {
		t.Fatal("final snapshot repeated", writes.Load())
	}
}
