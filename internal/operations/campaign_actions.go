package operations

import (
	"context"

	"ffuuzz/internal/model"
	"ffuuzz/internal/traffic"
)

// Keep the historical MCP field order and raw identity for receipt fingerprints.
// Only the effect's UUID is normalized; old request keys remain reusable.
type CampaignAction struct {
	CampaignID string `json:"campaign_id"`
	RequestKey string `json:"request_key"`
	RunID      string `json:"run_id,omitempty"`
}

// Both transports accept committed receipts before any campaign preparation.
func (s *CampaignService) SubmitCampaignStart(ctx context.Context, in CampaignAction) (*Operation, error) {
	return s.submitCampaignAction(ctx, in, true)
}

func (s *CampaignService) SubmitCampaignStop(ctx context.Context, in CampaignAction) (*Operation, error) {
	// Retain historical keyed receipts; new cancellations use the reserved run identity.
	if s.coordinator.RunStopEnabled() {
		// New stops are identified solely by run. Only pre-run legacy retries use a key.
		if in.RunID == "" {
			if in.RequestKey != "" {
				if old, err := s.coordinator.LookupRequest(ctx, in.RequestKey, "stop_campaign", in); err != nil || old != nil {
					return old, err
				}
			}
			return nil, Fail("RUN_ID_REQUIRED", "run_id is required for cancellation", KindInvalid)
		}
		return s.coordinator.RequestRunStop(ctx, RunStopInput{Kind: "http", ResourceID: in.CampaignID, RunID: in.RunID})
	}
	return s.submitCampaignAction(ctx, in, false)
}

func (s *CampaignService) submitCampaignAction(ctx context.Context, in CampaignAction, start bool) (*Operation, error) {
	id, err := NormalizeID(in.CampaignID)
	if err != nil {
		return nil, err
	}
	kind, interruption := "stop_campaign", ""
	command := s.stopCampaign
	if start {
		kind, interruption, command = "start_campaign", "campaign_start:"+id, s.startCampaign
	}
	// Validate mutable state inside accepted work, so retries always retrieve their
	// original receipt even after the campaign changed or the process restarted.
	return s.coordinator.SubmitWithInterruption(ctx, in.RequestKey, kind, in, interruption, func(job context.Context) (string, any, error) {
		if start {
			var releaseGuard func()
			job = model.CopyFrozenCampaignInput(job, ctx)
			job, releaseGuard = traffic.BindHTTPGuardContext(traffic.CopyHTTPGuard(job, ctx))
			defer releaseGuard()
		}
		// The receipt records the effect; the caller reads campaign state separately.
		return id, nil, command(job, id)
	})
}
