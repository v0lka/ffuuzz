package operations

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"

	"ffuuzz/internal/model"
)

// CampaignFilterCreator preserves atomic selection without loading all matches.
type CampaignFilterCreator interface {
	CreateWithFilter(context.Context, model.Campaign, string, string, int, string) (int, error)
}

type CreateCampaignInput struct {
	Name         string               `json:"name"`
	RecordingIDs []string             `json:"recording_ids"`
	Config       model.CampaignConfig `json:"config"`
}

type CampaignRecordingFilter struct {
	Scheme, Host string
	Port         int
	PathPrefix   string
}

// Empty names remain valid on edit; creation separately requires a name.
func validateCampaignName(name string) error {
	if len(name) > 255 {
		return Fail("NAME_TOO_LONG", "name must not exceed 255 characters", KindInvalid)
	}
	return nil
}

func (f CampaignRecordingFilter) validate() error {
	if err := ValidateRecordingScheme(f.Scheme); err != nil {
		return err
	}
	if err := ValidateRecordingPort(f.Port); err != nil {
		return err
	}
	return ValidateRecordingHost(f.Host)
}

// The quick preset is explicit: ordinary creation keeps its supplied config.
func quickCampaignConfig(f CampaignRecordingFilter) model.CampaignConfig {
	return model.CampaignConfig{
		Target:    model.TargetURL{BaseURL: (model.TargetInfo{Scheme: f.Scheme, Host: f.Host, Port: f.Port}).Origin()},
		Limits:    model.CampaignLimits{Workers: 8, RPS: 50, MaxTests: 10000, ReqTimeoutMs: 3000},
		Mutations: model.MutationConfig{PathQuery: true, Headers: true, JSONBody: true, Params: true, Intensity: 0.6},
		Anomaly:   model.AnomalyConfig{Detect5xx: true, LatencyMultiplier: 3},
		Triage:    model.TriageConfig{ConfirmRuns: 3, EnableMinimization: true},
	}
}

func (s *CampaignService) prepareCampaign(ctx context.Context, in CreateCampaignInput, filter *CampaignRecordingFilter) (*model.Campaign, error) {
	// A new campaign has no saved key behind an editor's masked placeholder.
	if in.Config.Mutations.AuthHMACKey == model.MaskedSecretValue || in.Config.Mutations.AuthConfusionKey == model.MaskedSecretValue {
		return nil, Fail("INVALID_CONFIG", "enter mutation keys explicitly when creating a campaign", KindUnprocessable)
	}
	if err := s.validateMLPause(in.Config); err != nil {
		return nil, err
	}
	if err := validateCampaignName(in.Name); err != nil {
		return nil, err
	}
	if in.Name == "" {
		return nil, Fail("INVALID_NAME", "name must contain 1–255 bytes", KindInvalid)
	}
	if filter != nil {
		if err := filter.validate(); err != nil {
			return nil, err
		}
	}
	if s.cfg.Campaigns == nil || filter == nil && s.cfg.Recordings == nil {
		return nil, Fail("UNAVAILABLE", "campaign storage is unavailable", KindUnavailable)
	}
	if filter == nil {
		ids, origin, err := s.campaignRecordings(ctx, in.RecordingIDs, true)
		if err != nil {
			return nil, err
		}
		in.RecordingIDs = ids
		if in.Config.Target.BaseURL == "" {
			in.Config.Target.BaseURL = origin
		}
	}
	// Normalization must not change the request slice used by the receipt fingerprint.
	in.Config.Limits.EndpointWeights = slices.Clone(in.Config.Limits.EndpointWeights)
	if err := ValidateCampaignConfig(&in.Config); err != nil {
		return nil, Fail("INVALID_CONFIG", err.Error(), KindUnprocessable)
	}
	if err := s.backends.validateCampaignLLM(in.Config); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	return &model.Campaign{ID: uuid.NewString(), Name: in.Name, Status: model.CampaignCreated, CreatedAt: now, UpdatedAt: now, RecordingIDs: in.RecordingIDs, Config: in.Config}, nil
}

// Prepared metadata remains unchanged between durable acceptance and persistence.
func (s *CampaignService) saveCampaign(ctx context.Context, c *model.Campaign, filter *CampaignRecordingFilter) (*model.Campaign, error) {
	if filter == nil {
		if err := s.cfg.Campaigns.Create(ctx, *c); err != nil {
			return nil, campaignWriteError(err, "CREATE_FAILED")
		}
	} else {
		creator, ok := s.cfg.Campaigns.(CampaignFilterCreator)
		if !ok {
			return nil, Fail("UNAVAILABLE", "campaign filter creation is unavailable", KindUnavailable)
		}
		_, err := creator.CreateWithFilter(ctx, *c, filter.Scheme, filter.Host, filter.Port, filter.PathPrefix)
		if errors.Is(err, model.ErrNoMatchingRecordings) {
			return nil, Fail("NO_RECORDINGS", "no recordings match the specified filter", KindInvalid)
		}
		if err != nil {
			return nil, campaignWriteError(err, "CREATE_FAILED")
		}
		// Preserve the quick response: IDs are not loaded; progress starts at zero.
		c.RecordingIDs = []string{}
		c.Progress = &model.CampaignProgress{}
	}
	return c, nil
}
