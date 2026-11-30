package operations

import (
	"context"
	"time"

	"ffuuzz/internal/model"
)

type CampaignStatus struct {
	Campaign *model.Campaign      `json:"campaign"`
	Stats    *model.CampaignStats `json:"stats"`
}

// CampaignStatus supplies the same complete statistics to REST, SSE and MCP.
func (s *CampaignService) CampaignStatus(ctx context.Context, id string) (*CampaignStatus, error) {
	campaign, err := s.Campaign(ctx, id)
	if err != nil {
		return nil, err
	}
	// Statistics and runtime lookups use the identity returned by campaign storage.
	id = campaign.ID
	if s.cfg.Findings == nil {
		return nil, Fail("UNAVAILABLE", "finding statistics unavailable", KindUnavailable)
	}
	counts, err := s.cfg.Findings.CountByType(ctx, id)
	if err != nil {
		return nil, err
	}
	stats := &model.CampaignStats{
		RunID: campaign.ActiveRunID, CampaignID: id, Status: campaign.Status, TestsTotal: campaign.TestsDone,
		Execution: campaign.Execution, LastActivityAt: campaign.UpdatedAt,
		Timeouts: counts[model.FindingTimeout], ServerErrors: counts[model.FindingServerError],
		LatencyRegressions: counts[model.FindingLatencyRegression], RegexMatches: counts[model.FindingRegexMatch],
		StatusCodeChanges: counts[model.FindingStatusCodeChange], ResponseSizeChanges: counts[model.FindingResponseSize],
		HeaderChanges: counts[model.FindingHeaderChange], ResponseDiffs: counts[model.FindingResponseDiff],
		ConnectionErrors: counts[model.FindingConnectionError], OpenRedirects: counts[model.FindingOpenRedirect],
		Reflections: counts[model.FindingReflection], IsolationForestAnomalies: counts[model.FindingIsolationForest],
		EmbeddingAnomalies: counts[model.FindingEmbedding],
	}
	// Cumulative totals survive restarts; speed uses the latest run only.
	runTests := max(0, campaign.TestsDone-campaign.RunTestsStart)
	if campaign.StartedAt != nil && runTests > 0 {
		end := time.Now()
		if campaign.FinishedAt != nil {
			end = *campaign.FinishedAt
		}
		if seconds := end.Sub(*campaign.StartedAt).Seconds(); seconds > 0 {
			stats.TestsPerSec = float64(runTests) / seconds
		}
	}
	if source, ok := s.cfg.Findings.(interface {
		NotificationCounts(context.Context, string) (*model.CampaignNotifications, error)
	}); ok {
		stats.Notifications, err = source.NotificationCounts(ctx, id)
		if err != nil {
			return nil, err
		}
	}
	stats.RecordingSelection.Selected = len(campaign.RecordingIDs)
	// Recording metadata remains best effort, preserving existing REST behavior.
	if s.cfg.Recordings != nil {
		sessions, readErr := s.cfg.Recordings.GetByIDs(ctx, campaign.RecordingIDs)
		if readErr != nil && s.cfg.OnStatisticsError != nil {
			s.cfg.OnStatisticsError(readErr)
		}
		stats.RecordingSelection.Available = readErr == nil
		if readErr == nil {
			stats.RecordingSelection.Found = len(sessions)
			for _, session := range sessions {
				stats.RecordingSelection.Exchanges += session.EntryCount
			}
		}
	}
	return &CampaignStatus{Campaign: campaign, Stats: stats}, nil
}
