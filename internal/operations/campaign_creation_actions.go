package operations

import (
	"context"
	"encoding/json"

	"ffuuzz/internal/model"
)

// Preserve the existing MCP encoding so retained request fingerprints remain valid.
type CreateCampaignAction struct {
	RequestKey   string               `json:"request_key"`
	Name         string               `json:"name"`
	RecordingIDs []string             `json:"recording_ids"`
	Config       model.CampaignConfig `json:"config"`
}

type QuickCreateCampaignAction struct {
	RequestKey string                  `json:"request_key"`
	Name       string                  `json:"name"`
	Filter     CampaignRecordingFilter `json:"filter"`
}

// Retries inspect the original receipt before revalidating mutable recordings or backends.
func (s *CampaignService) SubmitCampaignCreate(ctx context.Context, in CreateCampaignAction) (*Operation, error) {
	const kind = "create_campaign"
	if previous, err := s.coordinator.LookupRequest(ctx, in.RequestKey, kind, in); err != nil || previous != nil {
		return previous, err
	}
	c, err := s.prepareCampaign(ctx, CreateCampaignInput{Name: in.Name, RecordingIDs: in.RecordingIDs, Config: in.Config}, nil)
	if err != nil {
		return nil, err
	}
	return s.submitPreparedCampaign(ctx, in.RequestKey, kind, in, c, nil)
}

func (s *CampaignService) SubmitQuickCampaignCreate(ctx context.Context, in QuickCreateCampaignAction) (*Operation, error) {
	const kind = "quick_create_campaign"
	if previous, err := s.coordinator.LookupRequest(ctx, in.RequestKey, kind, in); err != nil || previous != nil {
		return previous, err
	}
	c, err := s.prepareCampaign(ctx, CreateCampaignInput{Name: in.Name, Config: quickCampaignConfig(in.Filter)}, &in.Filter)
	if err != nil {
		return nil, err
	}
	return s.submitPreparedCampaign(ctx, in.RequestKey, kind, in, c, &in.Filter)
}

// Only the winning acceptance owns this prepared campaign and its database transaction.
func (s *CampaignService) submitPreparedCampaign(ctx context.Context, key, kind string, args any, c *model.Campaign, filter *CampaignRecordingFilter) (*Operation, error) {
	// Background work owns the exact configuration bytes that persistence will encode.
	data, err := json.Marshal(c.Config)
	if err != nil {
		return nil, Fail("INVALID_CONFIG", "campaign configuration cannot be encoded", KindUnprocessable)
	}
	var owned model.CampaignConfig
	if err := json.Unmarshal(data, &owned); err != nil {
		return nil, Fail("INVALID_CONFIG", "campaign configuration cannot be decoded", KindUnprocessable)
	}
	c.Config = owned
	return s.coordinator.SubmitForResource(ctx, key, kind, args, "", c.ID, func(job context.Context) (string, any, error) {
		_, err := s.saveCampaign(job, c, filter)
		// Retain the planned ID even when the commit acknowledgement is uncertain.
		return c.ID, nil, err
	})
}
