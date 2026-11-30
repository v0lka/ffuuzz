package engine

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"ffuuzz/internal/anomaly"
	"ffuuzz/internal/model"
	"ffuuzz/internal/triage"
	"github.com/rs/zerolog"
)

// Both confirmed and candidate signature reads must preserve storage failures.
func TestDedupReadFailureReachesCampaignFailureHandling(t *testing.T) {
	storageErr := errors.New("dedup storage unavailable")
	for _, kind := range []model.FindingType{model.FindingTimeout, model.FindingServerError, model.FindingRegexMatch} {
		for _, failureAt := range []int{1, 2} {
			t.Run(string(kind)+string(rune('0'+failureAt)), func(t *testing.T) {
				calls, failures := 0, 0
				store := &mockFindingStore{existsBySignatureFn: func(context.Context, string, string) (bool, error) {
					calls++
					if calls == failureAt {
						return false, storageErr
					}
					return false, nil
				}, createFn: func(context.Context, model.Finding) error {
					t.Error("finding must not be published after an uncertain dedup lookup")
					return nil
				}}
				worker := NewWorker(WorkerConfig{Findings: store, Triager: triage.NewTriager(), Logger: zerolog.Nop(),
					OnPersistenceError: func(err error) {
						failures++
						if !errors.Is(err, storageErr) {
							t.Error("storage cause lost", err)
						}
					}})
				err := worker.processorForTest().handleHit(context.Background(), anomaly.AnomalyHit{Type: kind}, model.RecordingSession{}, nil, "/", 1, nil)
				if !errors.Is(err, storageErr) || failures != 1 || calls != failureAt {
					t.Fatal(err, failures, calls)
				}
			})
		}
	}
}

// A real detector hit lost to storage cannot leave an apparently successful run.
func TestDedupReadFailureFailsCampaignAndTask(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }))
	defer target.Close()
	final := model.CampaignStatus("")
	store := &executionCampaignStore{mockCampaignStore: &mockCampaignStore{updateStatusFn: func(_ context.Context, _ string, _, next model.CampaignStatus) (bool, error) {
		final = next
		return true, nil
	}}}
	findings := &mockFindingStore{existsBySignatureFn: func(context.Context, string, string) (bool, error) {
		return false, errors.New("dedup read failed")
	}}
	engine := NewEngine(store, findings, &mockArtifactStore{}, nil, t.TempDir(), zerolog.Nop())
	config := model.CampaignConfig{Target: model.TargetURL{BaseURL: target.URL},
		Limits: model.CampaignLimits{Workers: 1, RPS: 100, MaxTests: 1, ReqTimeoutMs: 1000}, Anomaly: model.AnomalyConfig{Detect5xx: true}}
	seed := model.RecordingSession{ID: "seed", Entries: []model.Exchange{{Request: model.RequestData{Method: "GET", Path: "/"}}}}
	engine.runCampaign(context.Background(), "campaign", config, []model.RecordingSession{seed}, nil, nil)
	if final != model.CampaignFailed || store.snapshot.TasksFailed != 1 || store.snapshot.TasksCompleted != 0 {
		t.Fatal(final, store.snapshot)
	}
}
