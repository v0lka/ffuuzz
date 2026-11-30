package operations

import (
	"context"
	"time"

	"ffuuzz/internal/findingreport"
)

type ExportInput struct {
	Filter FindingFilter `json:"filter"`
	Format string        `json:"format"`
}

func (s *ReportService) Export(ctx context.Context, in ExportInput) (*findingreport.Export, error) {
	switch in.Format {
	case "json", "csv", "html", "markdown":
	default:
		return nil, Fail("INVALID_FORMAT", "format must be json, csv, html or markdown", KindInvalid)
	}
	filter, _, err := NormalizeFilter(in.Filter)
	if err != nil {
		return nil, err
	}
	ctx, finish, err := s.beginReport(ctx)
	if err != nil {
		return nil, err
	}
	defer finish()
	page, err := s.findings.ListFindings(ctx, in.Filter)
	if err != nil {
		return nil, err
	}
	r := findingreport.Report{SchemaVersion: 1, GeneratedAt: time.Now().UTC(), CampaignID: in.Filter.CampaignID, Entries: []findingreport.Entry{}, Redacted: true, NextOffset: page.NextOffset, Partial: page.Partial}
	// Every trimmed preview remains incomplete even if no valid cursor can be issued.
	continueAt := func(consumed int) {
		r.Partial = true
		r.NextOffset = nil
		next := filter.Offset + consumed
		if ValidatePage(filter.Limit, next) == nil {
			r.NextOffset = &next
		}
	}
	for i, f := range page.Findings {
		// Export previews must also omit URL credentials and query values.
		f.Endpoint = reportEndpoint(f.Endpoint)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		a, err := s.findings.Artifact(ctx, f.ID)
		if err != nil {
			return nil, err
		}
		entry := findingreport.Entry{Finding: f, EvidenceState: a.State, Artifact: a.Payload, Reproduction: []string{"Inspect the original artifact locally; this redacted preview is not an exact replay payload.", "Call reproduce_finding with this finding_id, runs 1–20 and a new request_key.", "Read get_finding_detail until reproduce_status is terminal; review controls and evidence."}}
		r.Entries = append(r.Entries, entry)
		out, err := findingreport.Render(r, in.Format)
		if err != nil {
			return nil, err
		}
		if len(out.Content) > MaxOutputBytes/2 {
			if i == 0 {
				return nil, Fail("OUTPUT_TOO_LARGE", "finding export exceeds preview limit", KindTooLarge)
			}
			r.Entries = r.Entries[:len(r.Entries)-1]
			continueAt(i)
			break
		}
	}
	// Include partial markers and cursor metadata in the final byte-budget check.
	for {
		out, err := findingreport.Render(r, in.Format)
		if err != nil {
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if len(out.Content) <= MaxOutputBytes/2 {
			return &out, nil
		}
		if len(r.Entries) <= 1 {
			return nil, Fail("OUTPUT_TOO_LARGE", "finding export exceeds preview limit", KindTooLarge)
		}
		r.Entries = r.Entries[:len(r.Entries)-1]
		continueAt(len(r.Entries))
	}
}
