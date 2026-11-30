package operations

import (
	"context"
	"errors"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations/jobruntime"
)

// Campaign commands keep validation and runner state changes together.
func validateBudgets(c model.CampaignConfig) error {
	_, durationErr := model.CampaignDuration(c.Limits.DurationSec)
	if c.Limits.Workers > 128 || c.Limits.RPS > 10000 || c.Limits.MaxTests > 10000000 || c.Limits.MaxTests < 0 || durationErr != nil {
		return Fail("INVALID_CONFIG", "campaign resource limits exceed allowed bounds", KindUnprocessable)
	}
	if c.Triage.ConfirmRuns < 0 || c.Triage.ConfirmRuns > 20 || c.Mutations.MaxBodyLen < 0 || c.Mutations.MaxBodyLen > model.MaxHTTPRequestBytes || len(c.Mutations.GrammarBNF) > 64<<10 || len(c.ExtractionRules) > 64 || len(c.Limits.EndpointWeights) > 4096 {
		return Fail("INVALID_CONFIG", "mutation, confirmation or extraction budget exceeded", KindUnprocessable)
	}
	return nil
}

func (s *CampaignService) Campaign(ctx context.Context, id string) (*model.Campaign, error) {
	id, err := NormalizeID(id)
	if err != nil {
		return nil, err
	}
	if s.cfg.Campaigns == nil {
		return nil, Fail("UNAVAILABLE", "campaign storage unavailable", KindUnavailable)
	}
	return readCampaign(ctx, id, s.cfg.Campaigns.GetByID)
}

// Both command lanes preserve the same not-found and decoding error contract.
func readCampaign(ctx context.Context, id string, read func(context.Context, string) (*model.Campaign, error)) (*model.Campaign, error) {
	c, err := read(ctx, id)
	if err != nil {
		return nil, err
	}
	if c == nil {
		return nil, Fail("NOT_FOUND", "campaign not found", KindNotFound)
	}
	return c, nil
}

func (s *CampaignService) startCampaign(ctx context.Context, id string) error {
	id, err := NormalizeID(id)
	if err != nil {
		return err
	}
	ctx, finish, err := s.coordinator.Tasks.BeginInterruptible(ctx, "campaign_start:"+id)
	if err != nil {
		return jobruntime.TaskError(err, Fail("UNAVAILABLE", "service is shutting down", KindUnavailable), nil)
	}
	defer finish()
	return s.changeCampaign(ctx, id, model.CampaignStarting, false)
}

func (s *CampaignService) stopCampaign(ctx context.Context, id string) error {
	id, err := NormalizeID(id)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// Interrupt preparation before waiting for the shared edit/lifecycle lock.
	interrupted, releaseStarts := s.coordinator.Tasks.InterruptWhile("campaign_start:" + id)
	defer releaseStarts()
	// A blocked edit must release that same lock without borrowing another data slot.
	_, releaseEdits := s.coordinator.Tasks.InterruptWhile("campaign_edit:" + id)
	defer releaseEdits()
	return s.changeCampaign(ctx, id, model.CampaignStopping, interrupted)
}

func (s *CampaignService) changeCampaign(ctx context.Context, id string, target model.CampaignStatus, interrupted bool) error {
	ctx, finish, err := s.coordinator.Control(ctx, "campaign", id)
	if err != nil {
		return err
	}
	defer finish()
	// Only stop commands consume the reserve; ordinary reads and starts use data capacity.
	read := s.Campaign
	if target == model.CampaignStopping && s.cfg.StopCampaigns != nil {
		read = func(ctx context.Context, id string) (*model.Campaign, error) {
			return readCampaign(ctx, id, s.cfg.StopCampaigns.CampaignForStop)
		}
	}
	c, err := read(ctx, id)
	if err != nil {
		return err
	}
	if !c.Status.CanTransitionTo(target) {
		if target == model.CampaignStopping {
			// A canceled startup may already have persisted its terminal state.
			if interrupted {
				return nil
			}
			return Fail("NOT_RUNNING", "campaign is not running", KindConflict)
		}
		if c.Status.CanStop() {
			return Fail("ALREADY_RUNNING", "campaign is already running", KindConflict)
		}
		return Fail("INVALID_STATE", "campaign cannot be started in its current state", KindUnprocessable)
	}
	if s.cfg.Runner == nil {
		return Fail("UNAVAILABLE", "campaign runner unavailable", KindUnavailable)
	}
	// Reads accepted during a transition cannot populate the next run's cache.
	s.statistics.invalidate(id)
	defer s.statistics.invalidate(id)
	if target == model.CampaignStarting {
		// Legacy endpoint baskets need an explicit interpretation before any traffic.
		if s.cfg.Recordings != nil {
			recordings, readErr := s.cfg.Recordings.GetByIDs(ctx, c.RecordingIDs)
			if readErr != nil {
				return storageError(readErr, "CHECK_FAILED")
			}
			for _, recording := range recordings {
				if recording.Kind == model.RecordingUnclassified {
					return Fail("RECORDING_KIND_REQUIRED", "choose independent or scenario for recording "+recording.ID, KindConflict)
				}
			}
		}
		if err := s.validateMLPause(c.Config); err != nil {
			return err
		}
		if err := ValidateCampaignConfig(&c.Config); err != nil {
			return Fail("INVALID_CONFIG", err.Error(), KindUnprocessable)
		}
		if err := s.backends.validateCampaignLLM(c.Config); err != nil {
			return err
		}
		err = s.cfg.Runner.StartCampaign(ctx, c)
		if errors.Is(err, model.ErrNoCampaignRecordings) {
			return Fail("NO_RECORDINGS", "select at least one recording before starting the campaign", KindUnprocessable)
		}
		if errors.Is(err, model.ErrCampaignNotEditable) {
			return Fail("CAMPAIGN_CHANGED", "campaign changed before startup; refresh and retry", KindConflict)
		}
		if errors.Is(err, model.ErrResourceLimit) {
			return Fail("RESOURCE_LIMIT", "concurrent campaign or worker limit reached; stop a campaign or reduce workers", KindBusy)
		}
		return err
	}
	return s.cfg.Runner.StopCampaign(ctx, id)
}
