package operations

import (
	"context"
	"testing"

	"ffuuzz/internal/model"
)

type refusedReportStore struct {
	LLMReportStore
	finished bool
}

func (*refusedReportStore) ClaimLLMReport(context.Context, string) (bool, error) { return false, nil }
func (s *refusedReportStore) FinishLLMReport(context.Context, model.LLMReport) error {
	s.finished = true
	return nil
}

type busyBatchStore struct {
	BatchStore
	stopped bool
}

func (*busyBatchStore) ClaimBatchItem(context.Context, string) (*model.AnalysisJobItem, error) {
	return nil, Fail("ANALYSIS_BUSY", "job already running", KindConflict)
}
func (s *busyBatchStore) StopBatch(context.Context, string, string, string, bool) (*model.AnalysisJob, error) {
	s.stopped = true
	return nil, nil
}

func TestUnclaimedJobsCannotFinalizeOwnedWork(t *testing.T) {
	report, batch := &refusedReportStore{}, &busyBatchStore{}
	s := NewEphemeral(Config{LLMReports: report, BatchJobs: batch})
	defer func() { _ = s.Close(context.Background()) }()
	s.runLLMReport(context.Background(), model.LLMReport{ID: canonicalCampaignID}, nil)
	s.runAnalysisBatch(context.Background(), model.AnalysisJob{ID: canonicalCampaignID})
	if report.finished || batch.stopped {
		t.Fatal("unclaimed work was finalized")
	}
}

func TestNilGRPCResultsBecomeNotFound(t *testing.T) {
	s := NewEphemeral(Config{GRPCFlow: detailFlow{}})
	defer func() { _ = s.Close(context.Background()) }()
	for _, kind := range []string{"recording", "finding"} {
		if _, err := s.GRPCObject(context.Background(), kind, canonicalCampaignID); PublicError(err).Code != "NOT_FOUND" {
			t.Fatal(kind, err)
		}
	}
}
