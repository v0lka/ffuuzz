package operations

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/google/uuid"
)

// A provider failure must finalize history without disclosing its panic value.
func TestAnalysisPanicFinishesHistoryAndKeepsSafeDiagnostics(t *testing.T) {
	history := &rootCauseHistory{}
	var diagnostic string
	calls := 0
	service := NewEphemeral(Config{AnalysisHistory: history,
		Analyzer: rootCauseAnalyzer(func(*model.FindingEvidence) (*model.LLMAnalysis, error) {
			calls++
			panic("PRIVATE_PROVIDER_RESPONSE /Users/private/credentials")
		}),
		OnBackgroundError: func(err error) { diagnostic = err.Error() },
	})
	defer func() {
		if err := service.Close(context.Background()); err != nil {
			t.Error(err)
		}
	}()
	result, err := service.runAnalysis(context.Background(), &model.Finding{ID: "finding", CampaignID: "campaign"}, preparedAnalysisEvidence(&model.FindingEvidence{State: "ready"}))
	if result != nil || PublicError(err).Code != "INTERNAL_ERROR" || calls != 1 || len(history.runs) != 1 {
		t.Fatal(result, err, calls, history.runs)
	}
	run := history.runs[0]
	if run.Status != "failed" || run.ErrorCode != "INTERNAL_ERROR" || run.CompletedAt == nil || run.Analysis != nil || len(run.Input) == 0 {
		t.Fatal("accepted history was not finalized", run)
	}
	if !strings.Contains(diagnostic, "stack=") || !strings.Contains(diagnostic, "TestAnalysisPanic") || strings.Contains(diagnostic, "PRIVATE_PROVIDER") || strings.Contains(diagnostic, "/Users/") {
		t.Fatal("unsafe or missing panic diagnostic", diagnostic)
	}
}

// Accepted batches isolate a broken provider to failed items and remain observable.
func TestAcceptedAnalysisBatchSurvivesProviderPanic(t *testing.T) {
	campaign := &backendCampaigns{id: uuid.NewString()}
	campaign.backend.Store("")
	findings, artifacts, dir, ids := backendEvidence(t, campaign.id)
	batch := &backendBatchStore{}
	history := &backendHistory{batch: batch}
	var calls, diagnostics atomic.Int32
	service := NewEphemeral(Config{Campaigns: campaign, Findings: findings, Artifacts: artifacts, ArtifactDir: dir,
		BatchJobs: batch, AnalysisHistory: history,
		Analyzer:          rootCauseAnalyzer(func(*model.FindingEvidence) (*model.LLMAnalysis, error) { calls.Add(1); panic("PRIVATE_RESPONSE") }),
		OnBackgroundError: func(error) { diagnostics.Add(1); panic("diagnostic callback failed") },
	})
	defer func() {
		if err := service.Close(context.Background()); err != nil {
			t.Error(err)
		}
	}()
	job, err := service.StartAnalysisBatch(context.Background(), campaign.id, "panic-batch-request", model.AnalysisBatchInput{FindingIDs: ids})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.After(3 * time.Second)
	for {
		state, err := service.BatchJob(context.Background(), job.ID)
		if err != nil {
			t.Fatal(err)
		}
		if state.Terminal() {
			break
		}
		select {
		case <-deadline:
			t.Fatal("batch remained active after panic")
		case <-time.After(time.Millisecond):
		}
	}
	// Shutdown joins the worker before inspecting its private history fixture.
	if err := service.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != int32(len(ids)) || diagnostics.Load() != int32(len(ids)) || len(history.runs) != len(ids) {
		t.Fatal(calls.Load(), diagnostics.Load(), history.runs)
	}
	items, err := service.BatchJobItems(context.Background(), job.ID, 50, 0)
	if err != nil || len(items) != len(ids) {
		t.Fatal(items, err)
	}
	for _, run := range history.runs {
		if run.Status != "failed" || run.ErrorCode != "INTERNAL_ERROR" || run.CompletedAt == nil {
			t.Fatal(run)
		}
	}
	for _, item := range items {
		if item.Status != "failed" || item.AnalysisID == "" {
			t.Fatal(item)
		}
	}
}
