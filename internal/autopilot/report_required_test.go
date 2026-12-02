package autopilot

import (
	"context"
	"errors"
	"testing"

	"ffuuzz/internal/autopilot/contract"
)

func TestRequiredReporterCannotCompleteWithMissingOrNonReadyAdvice(t *testing.T) {
	for _, outcome := range []string{"missing", "ready", "partial", "needs_input"} {
		t.Run(outcome, func(t *testing.T) {
			f := reportServiceCompletedRecon(t)
			snapshot := reportServiceCapture(t, f, reportServiceEmptyPorts(t))
			source, _, err := f.service.GetReportSource(context.Background(), f.id, snapshot.ID)
			if err != nil {
				t.Fatal(err)
			}
			delegation := ""
			if outcome != "missing" {
				candidate := reporterCandidate(t, *source)
				candidate.Outcome = outcome
				status := "completed"
				if outcome == "partial" {
					candidate.Limitations = []string{"Required source details could not be inspected"}
					status = outcome
				}
				if outcome == "needs_input" {
					candidate.Questions = []string{"Which missing reporting requirement should be used?"}
					status = outcome
				}
				delegation = reportServiceSavedReporter(t, f, snapshot.ID, status, candidate)
			}
			req := PublishTaskReportRequest{TaskID: f.id, SourceRef: snapshot.ID, ReporterDelegationRef: delegation, ReporterRequired: true}
			published, err := f.service.PublishTaskReport(context.Background(), req)
			if err != nil {
				t.Fatal(err)
			}
			report, err := f.service.GetTaskReport(context.Background(), f.id, published.ID)
			if err != nil || !report.ReporterRequired || report.CompletionEligible != (outcome == "ready") || report.Fallback != (outcome == "missing") {
				t.Fatal("required Reporter readiness was not enforced", report, err)
			}
			// A caller cannot reinterpret the same sealed output as advisory.
			req.ReporterRequired = false
			if _, err := f.service.PublishTaskReport(context.Background(), req); !errors.Is(err, contract.ErrConflict) {
				t.Fatal("publication changed the sealed reporting policy", err)
			}
		})
	}
}
