package operations

import (
	"context"
	"encoding/json"
	"strings"

	"ffuuzz/internal/findingreport"
	"ffuuzz/internal/model"
)

// Detailed exports have a separate whole-report budget; they never use previews.
const maxReportArtifactFindings = 100
const maxReportArtifactBytes = 4 << 20

func (s *ReportService) attachReportArtifacts(ctx context.Context, snapshot *model.CampaignReportSnapshot, options findingreport.CampaignOptions) error {
	if options.ArtifactMode == "none" {
		return nil
	}
	needed := false
	for _, section := range options.Sections {
		needed = needed || section == "evidence" || section == "reproduction"
	}
	if !needed {
		return nil
	}
	if len(snapshot.Findings) > maxReportArtifactFindings {
		return model.ErrReportLimit
	}
	remaining := maxReportArtifactBytes
	for i := range snapshot.Findings {
		if err := ctx.Err(); err != nil {
			return err
		}
		f := &snapshot.Findings[i]
		view := &model.ReportArtifact{State: "UNAVAILABLE", Redacted: options.ArtifactMode != "raw"}
		f.Artifact = view
		if s.cfg.Artifacts == nil || f.ArtifactID == "" || f.EvidenceState != "READY" {
			continue
		}
		a, err := s.cfg.Artifacts.GetByFindingID(ctx, f.ID)
		if err != nil {
			return err
		}
		// Do not substitute evidence published after the repeatable-read snapshot.
		if a == nil || a.ID != f.ArtifactID || a.FindingID != f.ID || a.State != "READY" {
			view.State = "RECEIPT_CHANGED"
			continue
		}
		if a.SHA256 == "" || a.SizeBytes <= 0 {
			view.State = "LEGACY_UNVERIFIED"
			continue
		}
		if a.SizeBytes > int64(remaining) {
			return model.ErrReportLimit
		}
		data, err := ReadPublishedArtifactData(ctx, s.cfg.ArtifactDir, *a)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			continue
		}
		remaining -= len(data)
		var payload model.ArtifactPayload
		if json.Unmarshal(data, &payload) != nil || payload.FindingID != f.ID || payload.CampaignID != snapshot.Campaign.ID {
			view.State = "IDENTITY_MISMATCH"
			continue
		}
		view.State, view.Verified = "VERIFIED", true
		// Reports include the ML score without its replay controls or configuration.
		payload.ML = nil
		payload.MLScore = model.SafeMLScore(payload.MLScore)
		// Typed serialization excludes unknown fields and any storage-only paths.
		if options.ArtifactMode == "raw" {
			data, err = json.Marshal(payload)
		} else {
			// Reports share the model-facing projection, including derived metadata.
			data, err = SanitizeJSON(payload)
		}
		if err != nil {
			return err
		}
		view.Content = data
		for index, exchange := range payload.Session.Entries {
			path := exchange.Request.Path
			if options.ArtifactMode == "raw" && exchange.Request.Query != "" {
				path += "?" + exchange.Request.Query
			}
			if options.ArtifactMode != "raw" {
				path = reportEndpoint(path)
			}
			view.Steps = append(view.Steps, model.ReportReplayStep{Order: index + 1, Method: reportText(exchange.Request.Method, 32), Endpoint: strings.ToValidUTF8(path, ""), Matched: payload.MatchedExchangeIndex != nil && *payload.MatchedExchangeIndex == index})
		}
	}
	return ctx.Err()
}
