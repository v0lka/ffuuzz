package engine

import (
	"context"
	"errors"
	"testing"

	"ffuuzz/internal/anomaly"
	"ffuuzz/internal/model"
	"ffuuzz/internal/triage"
	"github.com/rs/zerolog"
)

// A rejected insert owns no durable evidence and must not hold the run open.
func TestRejectedFindingAllowsCampaignFinalization(t *testing.T) {
	for _, cause := range []error{model.ErrStorageLimit, errors.Join(model.ErrFindingRejected, errors.New("insert rejected"))} {
		t.Run(cause.Error(), func(t *testing.T) {
			q := newCompletionQueue()
			store := &mockFindingStore{createFn: func(context.Context, model.Finding) error { return cause }}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			running := &campaignExecution{ctx: ctx, cancel: cancel}
			worker := NewWorker(WorkerConfig{CampaignID: "campaign", Findings: store, Campaigns: &mockCampaignStore{}, Triager: triage.NewTriager(), Artifacts: &mockArtifactStore{}, completions: q, OnPersistenceError: running.fail, Logger: zerolog.Nop()})
			err := worker.processorForTest().handleHit(context.Background(), anomaly.AnomalyHit{Type: model.FindingRegexMatch}, model.RecordingSession{}, nil, "/", 1, nil)
			if !errors.Is(err, cause) || q.ordinary != 0 || q.bytes != 0 || len(q.pending) != 0 {
				t.Fatal("rejected evidence retained resources", err, q.ordinary, q.bytes)
			}
			status, _ := running.outcome(context.Background(), 0)
			if status != model.CampaignFailed || ctx.Err() == nil {
				t.Fatal("rejected publication did not cancel and fail its run", status, ctx.Err())
			}
			writes, releases := 0, 0
			e := NewEngine(&mockCampaignStore{updateStatusFn: func(_ context.Context, _ string, _, next model.CampaignStatus) (bool, error) {
				if next != model.CampaignFailed {
					t.Errorf("status = %s", next)
				}
				writes++
				return true, nil
			}}, store, &mockArtifactStore{}, nil, t.TempDir(), zerolog.Nop())
			e.completions = q
			active := &campaignRuntime{cancel: func(error) {}, release: func() { releases++ }}
			e.running["campaign"] = active
			if err := e.completeCampaign(context.Background(), "campaign", active, model.CampaignFailed, model.CampaignRunning); err != nil {
				t.Fatal(err)
			}
			if writes != 1 || releases != 1 || e.IsRunning("campaign") {
				t.Fatal(writes, releases)
			}
		})
	}
}

type unrelatedCompletionClaims struct {
	mockFindingStore
	claims int
}

func (s *unrelatedCompletionClaims) ClaimReproduction(context.Context) (*model.ReproductionAttempt, error) {
	s.claims++
	return nil, nil
}

// Reproduction admission waits for its own receipt, not another run's outage.
func TestReproductionIgnoresUnrelatedCompletionFailure(t *testing.T) {
	q := newCompletionQueue()
	if err := q.Try(context.Background(), "other", func(context.Context) error { return errors.New("offline") }, nil); err == nil {
		t.Fatal("outage hidden")
	}
	store := &unrelatedCompletionClaims{}
	w := NewReproduceWorker(store, &mockArtifactStore{}, t.TempDir(), zerolog.Nop())
	w.completions = q
	w.poll(context.Background())
	if store.claims != 1 {
		t.Fatal("unrelated receipt blocked reproduction")
	}
	if len(q.pending) != 1 {
		t.Fatal("unrelated receipt lost")
	}
}

type uncertainThenRejectedFindingStore struct {
	mockFindingStore
	attempts int
}

func (s *uncertainThenRejectedFindingStore) CreateWithArtifact(context.Context, model.Finding, model.Artifact) error {
	s.attempts++
	if s.attempts == 1 {
		return errors.New("commit acknowledgement lost")
	}
	return errors.Join(model.ErrFindingRejected, model.ErrStorageLimit)
}

// A later rejected retry cannot prove that an earlier uncertain commit failed.
func TestFindingRetryRejectionRetainsUncertainInitialCommit(t *testing.T) {
	q := newCompletionQueue()
	store := &uncertainThenRejectedFindingStore{}
	w := NewWorker(WorkerConfig{CampaignID: "campaign", Findings: store, Campaigns: &mockCampaignStore{}, Triager: triage.NewTriager(), Artifacts: &mockArtifactStore{}, completions: q, Logger: zerolog.Nop()})
	if err := w.processorForTest().handleHit(context.Background(), anomaly.AnomalyHit{Type: model.FindingRegexMatch}, model.RecordingSession{}, nil, "/", 1, nil); err == nil {
		t.Fatal("uncertain commit hidden")
	}
	if store.attempts < 2 || !q.hasCampaignDrafts("campaign") || q.bytes == 0 {
		t.Fatal("uncertain evidence discarded", store.attempts, q.ordinary, q.bytes)
	}
	if err := q.Flush(context.Background()); err == nil || !q.hasCampaignDrafts("campaign") {
		t.Fatal("retry discarded uncertain evidence", err)
	}
}
