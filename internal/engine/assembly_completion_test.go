package engine

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/corpus"
	"ffuuzz/internal/model"
	"github.com/rs/zerolog"
)

type assemblyFailureStore struct {
	mockCampaignStore
	writes       int
	acknowledged bool
	reason       string
	status       model.CampaignStatus
	budget       time.Duration
}

func (s *assemblyFailureStore) CompleteRun(ctx context.Context, _ string, status model.CampaignStatus, _ model.ExecutionStats, reason string) error {
	s.writes++
	s.reason, s.status = reason, status
	if deadline, ok := ctx.Deadline(); ok {
		s.budget = time.Until(deadline)
	}
	if !s.acknowledged {
		return errors.New("temporary database failure")
	}
	return nil
}

func TestAssemblyFailureRetainsReasonAndOwnerUntilFinalWrite(t *testing.T) {
	for _, cancelled := range []bool{false, true} {
		store := &assemblyFailureStore{}
		var logs bytes.Buffer
		e := NewEngine(store, &mockFindingStore{}, &mockArtifactStore{}, nil, t.TempDir(), zerolog.New(&logs))
		active := &campaignRuntime{run: &model.CampaignRun{ID: "run"}}
		e.running["campaign"] = active
		ctx, cancel := context.WithCancel(context.Background())
		if cancelled {
			cancel()
		}
		prepared := &preparedRun{config: model.CampaignConfig{Limits: model.CampaignLimits{DurationSec: -1}}, source: corpus.MemorySource{}}
		e.runCampaignSource(ctx, "campaign", prepared)
		cancel()
		if !e.IsRunning("campaign") || !strings.Contains(logs.String(), "pending retry") || store.budget < 2*time.Second || store.writes != 3 {
			t.Fatal("failed finalization lost ownership or diagnosis", logs.String(), store)
		}
		if !cancelled && (store.reason != string(model.RunExecutionFailed) || store.status != model.CampaignFailed) {
			t.Fatal("assembly failure lost terminal cause", store)
		}
		if cancelled && (store.status != model.CampaignStopped || store.reason == "") {
			t.Fatal("cancellation was recorded as a generic failure", store)
		}
		store.acknowledged = true
		if err := e.completions.Flush(context.Background()); err != nil || e.IsRunning("campaign") || store.writes != 4 {
			t.Fatal("finalization could not recover", err)
		}
	}
}
