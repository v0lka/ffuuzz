package operations

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/google/uuid"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations/jobruntime"
	"ffuuzz/internal/traffic"
)

// FrozenCampaignCreate is a trusted application command. It creates no mutable
// recording links: source identity belongs to the immutable task manifest.
// REST/MCP must not register this command or accept its preparation callback.
type FrozenCampaignCreate struct {
	RequestKey  string               `json:"request_key"`
	Name        string               `json:"name"`
	InputRef    string               `json:"input_ref"`
	InputSHA256 string               `json:"input_sha256"`
	Config      model.CampaignConfig `json:"config"`
}

type CampaignPreparation func(context.Context, Operation) (context.Context, error)

// Ownership links and scope are committed by prepare before the first campaign
// effect. The durable application ledger owns duplicate/lost acknowledgements.
func (s *CampaignService) SubmitFrozenCampaignCreate(ctx context.Context, in FrozenCampaignCreate, prepare CampaignPreparation) (*Operation, error) {
	const kind = "create_campaign"
	if prepare == nil {
		return nil, Fail("INVALID_ARGUMENTS", "trusted preparation is required", KindInvalid)
	}
	if old, err := s.coordinator.LookupRequest(ctx, in.RequestKey, kind, in); err != nil || old != nil {
		return old, err
	}
	if _, err := NormalizeID(in.InputRef); err != nil {
		return nil, err
	}
	digest, err := hex.DecodeString(in.InputSHA256)
	if err != nil || len(digest) != 32 {
		return nil, Fail("INVALID_ARGUMENTS", "input identity is invalid", KindInvalid)
	}
	if in.Name == "" || validateCampaignName(in.Name) != nil {
		return nil, Fail("INVALID_NAME", "campaign name is invalid", KindInvalid)
	}
	if s.cfg.Campaigns == nil {
		return nil, Fail("UNAVAILABLE", "campaign storage unavailable", KindUnavailable)
	}
	if err := s.validateMLPause(in.Config); err != nil {
		return nil, err
	}
	ownedRaw, err := json.Marshal(in.Config)
	if err != nil {
		return nil, Fail("INVALID_CONFIG", "campaign config is invalid", KindInvalid)
	}
	var config model.CampaignConfig
	if json.Unmarshal(ownedRaw, &config) != nil {
		return nil, Fail("INVALID_CONFIG", "campaign config is invalid", KindInvalid)
	}
	if err := ValidateCampaignConfig(&config); err != nil {
		return nil, Fail("INVALID_CONFIG", "campaign config is invalid", KindUnprocessable)
	}
	if err := s.backends.validateCampaignLLM(config); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	c := &model.Campaign{ID: uuid.NewString(), Name: in.Name, Status: model.CampaignCreated, CreatedAt: now, UpdatedAt: now, RecordingIDs: []string{}, Config: config}
	op, err := newOperation(in.RequestKey, kind, in)
	if err != nil {
		return nil, err
	}
	op.ResourceID = c.ID
	return s.coordinator.Coordinator.Submit(ctx, jobruntime.Submission{Operation: op, Prepare: prepare}, func(job context.Context) (string, any, error) {
		_, err := s.saveCampaign(job, c, nil)
		return c.ID, nil, err
	})
}

// SubmitBoundCampaignStart reserves the exact run in the ordinary ledger. The
// trusted callback attaches that run to its task and supplies frozen inputs and
// the HTTP guard before preparation can enter the runner.
func (s *CampaignService) SubmitBoundCampaignStart(ctx context.Context, in CampaignAction, prepare CampaignPreparation) (*Operation, error) {
	if prepare == nil {
		return nil, Fail("INVALID_ARGUMENTS", "trusted preparation is required", KindInvalid)
	}
	id, err := NormalizeID(in.CampaignID)
	if err != nil {
		return nil, err
	}
	op, err := newOperation(in.RequestKey, "start_campaign", in)
	if err != nil {
		return nil, err
	}
	guard := func(job context.Context, accepted Operation) (context.Context, error) {
		job, err := s.coordinator.prepareCampaignRun(job, accepted)
		if err != nil {
			return job, err
		}
		return prepare(job, accepted)
	}
	return s.coordinator.Coordinator.Submit(ctx, jobruntime.Submission{Operation: op, Interruption: "campaign_start:" + id, Prepare: guard}, func(job context.Context) (string, any, error) {
		job, release := traffic.BindHTTPGuardContext(job)
		defer release()
		return id, nil, s.startCampaign(job, id)
	})
}
