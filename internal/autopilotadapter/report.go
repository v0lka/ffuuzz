// Package autopilotadapter binds autopilot ports to application read capabilities.
package autopilotadapter

import (
	"context"
	"encoding/json"
	"errors"

	"ffuuzz/internal/autopilot"
	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
)

// ReportRunReader reads an exact retained run, never campaign totals or latest state.
type ReportRunReader interface {
	GetRun(context.Context, string, string) (*model.CampaignRun, error)
}

type reportRunFindingReader interface {
	ReportRunFindingRefs(context.Context, string, string, int, int) ([]string, error)
}

// FindingEvidenceReader supplies one bounded local evidence capture.
type FindingEvidenceReader interface {
	CaptureFindingEvidence(context.Context, string, int64) (*operations.FindingEvidenceSource, error)
}

// NewReportCapturePorts prepares read-only projections. Task ownership and report
// admission remain in autopilot; construction performs no reads or effects.
func NewReportCapturePorts(runs ReportRunReader, findings contract.RunFindingReader, reader FindingEvidenceReader) (autopilot.ReportCapturePorts, error) {
	if runs == nil || findings == nil || reader == nil {
		return autopilot.ReportCapturePorts{}, contract.ErrInvalid
	}
	return autopilot.ReportCapturePorts{
		Run: func(ctx context.Context, campaign, id string) (contract.ReportRun, error) {
			if !canonicalID(campaign) || !canonicalID(id) {
				return contract.ReportRun{}, contract.ErrInvalid
			}
			run, err := runs.GetRun(ctx, campaign, id)
			if err != nil {
				return contract.ReportRun{}, reportReadError(err)
			}
			if run == nil {
				return contract.ReportRun{}, contract.ErrNotFound
			}
			if run.CampaignID != campaign || run.ID != id || run.TestsDone < 0 || run.FindingsN < 0 {
				return contract.ReportRun{}, contract.ErrConflict
			}
			status := "unknown"
			switch run.Status {
			case model.CampaignCreated, model.CampaignStarting, model.CampaignRunning, model.CampaignStopping, model.CampaignStopped, model.CampaignFinished, model.CampaignFailed:
				status = string(run.Status)
			}
			return contract.ReportRun{CampaignRef: campaign, RunRef: id, Status: status, StatisticsAvailable: run.Execution.Available, TestsTotal: int64(run.TestsDone), RawFindings: int64(run.FindingsN)}, nil
		},
		Findings: func(ctx context.Context, campaign, run string, limit, offset int) ([]string, error) {
			if !canonicalID(campaign) || !canonicalID(run) || limit < 1 || limit > contract.MaxReportFindings+1 || offset < 0 || offset > contract.MaxReportFindings {
				return nil, contract.ErrInvalid
			}
			var refs []string
			var err error
			if history, ok := findings.(reportRunFindingReader); ok {
				refs, err = history.ReportRunFindingRefs(ctx, campaign, run, limit, offset)
			} else {
				refs, err = findings.RunFindingRefs(ctx, campaign, run, limit, offset)
			}
			if err != nil {
				return nil, reportReadError(err)
			}
			return append([]string{}, refs...), nil
		},
		Finding: func(ctx context.Context, sourceID, campaign, id string, runs []string) (contract.ReportFinding, error) {
			if !canonicalID(sourceID) || !canonicalID(campaign) || !canonicalID(id) || len(runs) == 0 || len(runs) > contract.MaxReportFindings {
				return contract.ReportFinding{}, contract.ErrInvalid
			}
			seen := make(map[string]bool, len(runs))
			for _, run := range runs {
				if !canonicalID(run) || seen[run] {
					return contract.ReportFinding{}, contract.ErrInvalid
				}
				seen[run] = true
			}
			source, err := reader.CaptureFindingEvidence(ctx, id, 4<<20)
			if operations.PublicError(err).Code == "NOT_FOUND" {
				// Retain the captured run membership when its mutable finding row
				// has since disappeared. Absence cannot become a clean run.
				source, err = &operations.FindingEvidenceSource{Finding: model.Finding{ID: id, CampaignID: campaign}, State: "unavailable"}, nil
			}
			if err != nil {
				return contract.ReportFinding{}, reportReadError(err)
			}
			if source == nil || source.Finding.ID != id || source.Finding.CampaignID != campaign {
				return contract.ReportFinding{}, contract.ErrConflict
			}
			detail, evidence := ProjectFindingEvidence(source, runs, sourceID)
			return contract.ReportFinding{FindingRef: detail.FindingRef, RunRefs: append([]string{}, detail.RunRefs...), Type: detail.Type, Status: detail.HistoricalStatus, Severity: detail.Severity, EvidenceRef: evidence.EvidenceRef, EvidenceState: evidence.State, Evidence: append(json.RawMessage{}, evidence.Payload...)}, nil
		},
	}, nil
}

// Preserve the report boundary's error vocabulary without exposing application errors.
func reportReadError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if operations.PublicError(err).Code == "NOT_FOUND" {
		return contract.ErrNotFound
	}
	return contract.ErrRoleUnavailable
}
