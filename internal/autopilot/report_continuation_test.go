package autopilot

import (
	"context"
	"slices"
	"testing"

	"ffuuzz/internal/autopilot/contract"
)

func completedReportContinuation(t *testing.T) (fixture, string) {
	t.Helper()
	f, original := continuationFixture(t, false)
	continuationAsk(t, f, original)
	req := continuationAnswer(t, f, original)
	receipt, err := f.service.ContinueStep(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	delegation, err := f.service.AcceptDelegation(context.Background(), AcceptDelegationRequest{Command: f.cmd("report-successor"), PlanVersion: 2, StepID: receipt.EntityID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.CompleteDelegation(context.Background(), CompleteDelegationRequest{Command: f.cmd("report-successor-ready"), DelegationID: delegation.EntityID, Status: "completed", Result: reportServiceReconResult(t)}); err != nil {
		t.Fatal(err)
	}
	return f, receipt.EntityID
}

func TestContinuationReportPreservesHistoryAndCompletesOnlyWithReadySuccessor(t *testing.T) {
	f, successor := completedReportContinuation(t)
	snapshot := reportServiceCapture(t, f, reportServiceEmptyPorts(t))
	source, _, err := f.service.GetReportSource(context.Background(), f.id, snapshot.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(source.Continuations) != 1 || !slices.Contains(source.Gaps, "unfinished_steps") || len(source.BlockingGaps) != 0 || len(source.HistoricalGaps) != 1 || source.HistoricalGaps[0].StepRef != f.steps[0].ID {
		t.Fatal("historical work was hidden or treated as current blocking work", source)
	}
	found := false
	for _, step := range source.Steps {
		if step.Ref == f.steps[0].ID {
			found = step.Status == "needs_input" && step.Result != nil && step.Result.Outcome == "needs_input" && step.ContinuedByStepID == successor && !step.Superseded
		}
	}
	if !found {
		t.Fatal("continuation rewrote original status/result or waived the goal")
	}
	reporter := reportServiceSavedReporter(t, f, snapshot.ID, "completed", reporterCandidate(t, *source))
	final, err := f.service.PublishTaskReport(context.Background(), PublishTaskReportRequest{TaskID: f.id, SourceRef: snapshot.ID, ReporterDelegationRef: reporter, ReporterRequired: true})
	if err != nil {
		t.Fatal(err)
	}
	report, err := f.service.GetTaskReport(context.Background(), f.id, final.ID)
	if err != nil || !report.CompletionEligible || report.Fallback || len(report.PendingSteps) != 0 {
		t.Fatal("ready continuation did not satisfy the original obligation", report, err)
	}
	if _, err := f.service.Finalize(context.Background(), FinalizeRequest{Command: f.cmd("report-finalize"), State: contract.Completed, ReportRef: final.ID}); err != nil {
		t.Fatal(err)
	}
	view, _ := f.service.Get(context.Background(), f.id)
	if view.Document.Task.GoalVersion != 1 || len(view.Document.GoalRevisions) != 0 || view.Document.Steps[f.steps[0].ID].Status != "needs_input" {
		t.Fatal("completed report lost original obligation history")
	}
}

func TestContinuationDoesNotCoverCurrentMissingFactsOrNonReadyLeaf(t *testing.T) {
	for _, scenario := range []string{"same_code_current_gap", "missing_manifest", "inexact_counts", "missing_evidence", "nonready_successor", "legacy_gap_without_proof"} {
		t.Run(scenario, func(t *testing.T) {
			f, successor := completedReportContinuation(t)
			snapshot := reportServiceCapture(t, f, reportServiceEmptyPorts(t))
			source, _, err := f.service.GetReportSource(context.Background(), f.id, snapshot.ID)
			if err != nil {
				t.Fatal(err)
			}
			view, _ := f.service.Get(context.Background(), f.id)
			switch scenario {
			case "same_code_current_gap":
				reportGap(source, "unfinished_steps")
			case "missing_manifest":
				source.ManifestComplete = false
			case "inexact_counts":
				source.CountsExact = false
			case "missing_evidence":
				reportGap(source, "evidence_incomplete")
			case "legacy_gap_without_proof":
				source.BlockingGaps = nil
				source.HistoricalGaps = nil
			case "nonready_successor":
				step := view.Document.Steps[successor]
				step.Status = "partial"
				view.Document.Steps[successor] = step
			}
			if reportGoalEligible(view.Document, source) {
				t.Fatal("continuation concealed an unresolved requirement", scenario)
			}
		})
	}
}
