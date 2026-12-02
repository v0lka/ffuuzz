package operations

import (
	"context"
	"errors"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations/jobruntime"
)

// Repetition is an execution capability, independent of metadata-only history reads.
type CampaignRunRepeater interface {
	RepeatCampaignRun(context.Context, *model.Campaign, string) error
}

type RunInputDeleter interface {
	DeleteRunInputs(context.Context, string, string) error
}

type RepeatRunAction struct {
	CampaignID string `json:"campaign_id"`
	RunID      string `json:"run_id"`
	RequestKey string `json:"request_key"`
}

// The normal durable ledger owns retries and preparation cancellation for both transports.
func (s *CampaignService) SubmitRunRepeat(ctx context.Context, in RepeatRunAction) (*Operation, error) {
	id, err := NormalizeID(in.CampaignID)
	if err != nil {
		return nil, err
	}
	run, err := NormalizeID(in.RunID)
	if err != nil {
		return nil, err
	}
	return s.coordinator.SubmitWithInterruption(ctx, in.RequestKey, "repeat_campaign_run", in, "campaign_start:"+id, func(job context.Context) (string, any, error) {
		return id, nil, s.repeatRun(job, id, run)
	})
}

func (s *CampaignService) repeatRun(ctx context.Context, id, run string) error {
	ctx, finish, err := s.coordinator.Tasks.BeginInterruptible(ctx, "campaign_start:"+id)
	if err != nil {
		return jobruntime.TaskError(err, Fail("UNAVAILABLE", "service is shutting down", KindUnavailable), nil)
	}
	defer finish()
	ctx, unlock, err := s.coordinator.Control(ctx, "campaign", id)
	if err != nil {
		return err
	}
	defer unlock()
	campaign, err := s.Campaign(ctx, id)
	if err != nil {
		return err
	}
	if campaign.Status.Active() {
		return Fail("ALREADY_RUNNING", "campaign is already running", KindConflict)
	}
	if !campaign.Status.CanTransitionTo(model.CampaignStarting) {
		return Fail("INVALID_STATE", "campaign cannot be started", KindConflict)
	}
	if s.cfg.RunRepeater == nil {
		return Fail("UNAVAILABLE", "run repetition is unavailable", KindUnavailable)
	}
	s.statistics.invalidate(id)
	defer s.statistics.invalidate(id)
	err = s.cfg.RunRepeater.RepeatCampaignRun(ctx, campaign, run)
	switch {
	case errors.Is(err, model.ErrMLPaused):
		return Fail("ML_PAUSED", "experimental ML is paused", KindUnavailable)
	case errors.Is(err, model.ErrRunInputsUnavailable):
		return Fail("RUN_INPUTS_UNAVAILABLE", "saved run inputs are absent or expired", KindConflict)
	case errors.Is(err, model.ErrIncompatibleRun):
		return Fail("INCOMPATIBLE_RUN", "saved run algorithm or format is incompatible", KindConflict)
	case errors.Is(err, model.ErrResourceLimit):
		return Fail("RESOURCE_LIMIT", "campaign execution capacity reached", KindBusy)
	case errors.Is(err, model.ErrCampaignNotEditable):
		return Fail("CAMPAIGN_CHANGED", "campaign changed before repetition", KindConflict)
	}
	return err
}

// Explicit removal preserves the run history and never returns retained payload bytes.
func (s *CampaignService) DeleteRunInputs(ctx context.Context, campaign, run string) error {
	campaign, err := NormalizeID(campaign)
	if err != nil {
		return err
	}
	run, err = NormalizeID(run)
	if err != nil {
		return err
	}
	ctx, finish, err := s.editControl(ctx, campaign)
	if err != nil {
		return err
	}
	defer finish()
	if _, err = s.CampaignRun(ctx, campaign, run); err != nil {
		return err
	}
	if s.cfg.RunInputs == nil {
		return Fail("UNAVAILABLE", "saved run inputs are unavailable", KindUnavailable)
	}
	return s.cfg.RunInputs.DeleteRunInputs(ctx, campaign, run)
}
