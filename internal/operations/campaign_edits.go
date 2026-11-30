package operations

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations/jobruntime"
)

// CampaignEditor is an optional write capability; readers and runners need no
// edit methods. Stores must recheck editability atomically with the write.
type CampaignEditor interface {
	Update(context.Context, string, time.Time, model.CampaignEdit) error
	AddRecordingsByFilter(context.Context, string, string, string, int, string) (int, error)
}

type EditCampaignInput model.CampaignEdit

// Stop may cancel queued edits or input deletion before waiting for their lock.
// Stores keep their transactional commit rules; interrupted work is never retried here.
func (s *CampaignService) editControl(ctx context.Context, id string) (context.Context, func(), error) {
	id, err := NormalizeID(id)
	if err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	ctx, finish, err := s.coordinator.Tasks.BeginInterruptible(ctx, "campaign_edit:"+id)
	if err != nil {
		cancel()
		return nil, nil, jobruntime.TaskError(err, Fail("UNAVAILABLE", "service is shutting down", KindUnavailable), nil)
	}
	release := func() { finish(); cancel() }
	ctx, unlock, err := s.coordinator.Control(ctx, "campaign", id)
	if err != nil {
		release()
		return nil, nil, err
	}
	return ctx, func() { unlock(); release() }, nil
}

// Public error codes remain specific to the existing REST commands.
func campaignWriteError(err error, code string) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, model.ErrCampaignNotFound) {
		return Fail("NOT_FOUND", "campaign not found", KindNotFound)
	}
	if errors.Is(err, model.ErrCampaignNotEditable) {
		return Fail("INVALID_STATE", "campaign no longer accepts changes", KindConflict)
	}
	if errors.Is(err, model.ErrCampaignConfigChanged) {
		return Fail("CAMPAIGN_CONFIG_CHANGED", "campaign settings changed while you were editing", KindConflict)
	}
	if errors.Is(err, model.ErrCampaignRecordingsChanged) {
		return Fail("CAMPAIGN_RECORDINGS_CHANGED", "campaign recording selection changed while you were editing", KindConflict)
	}
	return storageError(err, code)
}

// Commands share the same canonical UUID lock as start and stop. The store also
// guards against a state change after the read or a write outside this service.
func (s *CampaignService) editableCampaign(ctx context.Context, id string) (*model.Campaign, CampaignEditor, error) {
	c, err := s.Campaign(ctx, id)
	if err != nil {
		return nil, nil, campaignWriteError(err, "GET_FAILED")
	}
	editor, ok := s.cfg.Campaigns.(CampaignEditor)
	if !ok {
		return nil, nil, Fail("UNAVAILABLE", "campaign editing is unavailable", KindUnavailable)
	}
	return c, editor, nil
}

func normalizeCampaignRevision(revision *string, fieldIncluded bool) (*string, bool) {
	if revision == nil {
		return nil, true
	}
	if !fieldIncluded || len(*revision) != sha256.Size*2 {
		return nil, false
	}
	decoded, err := hex.DecodeString(*revision)
	if err != nil {
		return nil, false
	}
	canonical := hex.EncodeToString(decoded)
	return &canonical, true
}

func (s *CampaignService) EditCampaign(ctx context.Context, id string, in EditCampaignInput) (*model.Campaign, error) {
	if in.Name == nil && in.RecordingIDs == nil && in.Config == nil {
		return nil, Fail("INVALID_BODY", "at least one field (name, recording_ids, or config) is required", KindInvalid)
	}
	var valid bool
	if in.ExpectedConfigRevision, valid = normalizeCampaignRevision(in.ExpectedConfigRevision, in.Config != nil); !valid {
		return nil, Fail("INVALID_BODY", "expected_config_revision requires config and a valid revision", KindInvalid)
	}
	if in.ExpectedRecordingRevision, valid = normalizeCampaignRevision(in.ExpectedRecordingRevision, in.RecordingIDs != nil); !valid {
		return nil, Fail("INVALID_BODY", "expected_recording_revision requires recording_ids and a valid revision", KindInvalid)
	}
	ctx, finish, err := s.editControl(ctx, id)
	if err != nil {
		return nil, err
	}
	defer finish()
	c, editor, err := s.editableCampaign(ctx, id)
	if err != nil {
		return nil, err
	}
	if !c.Status.CanEdit() {
		kind := KindUnprocessable
		if c.Status.Active() {
			kind = KindConflict
		}
		return nil, Fail("INVALID_STATE", "cannot edit campaign in state: "+string(c.Status), kind)
	}
	if in.Name != nil {
		if err := validateCampaignName(*in.Name); err != nil {
			return nil, err
		}
		c.Name = *in.Name
	}
	if in.RecordingIDs != nil {
		ids, _, err := s.campaignRecordings(ctx, *in.RecordingIDs, false)
		if err != nil {
			return nil, err
		}
		c.RecordingIDs = ids
		in.RecordingIDs = &ids
	}
	if in.Config != nil {
		if err := s.validateMLPause(*in.Config); err != nil {
			return nil, err
		}
		cfg := *in.Config
		// A masked read means keep the current secret; an explicit empty value clears it.
		if cfg.Mutations.AuthHMACKey == model.MaskedSecretValue {
			cfg.Mutations.AuthHMACKey = c.Config.Mutations.AuthHMACKey
		}
		if cfg.Mutations.AuthConfusionKey == model.MaskedSecretValue {
			cfg.Mutations.AuthConfusionKey = c.Config.Mutations.AuthConfusionKey
		}
		if err := ValidateCampaignConfig(&cfg); err != nil {
			return nil, Fail("INVALID_CONFIG", err.Error(), KindUnprocessable)
		}
		if err := s.backends.validateCampaignLLM(cfg); err != nil {
			return nil, err
		}
		c.Config = cfg
		in.Config = &cfg
	}
	// Fence statistics loaded before or during the persisted edit.
	s.statistics.invalidate(c.ID)
	defer s.statistics.invalidate(c.ID)
	c.UpdatedAt = time.Now().UTC()
	if err := editor.Update(ctx, c.ID, c.UpdatedAt, model.CampaignEdit(in)); err != nil {
		return nil, campaignWriteError(err, "UPDATE_FAILED")
	}
	return c, nil
}

func (s *CampaignService) AddCampaignRecordings(ctx context.Context, id string, filter CampaignRecordingFilter) (int, error) {
	if err := filter.validate(); err != nil {
		return 0, err
	}
	ctx, finish, err := s.editControl(ctx, id)
	if err != nil {
		return 0, err
	}
	defer finish()
	c, editor, err := s.editableCampaign(ctx, id)
	if err != nil {
		return 0, err
	}
	if !c.Status.CanEdit() {
		return 0, Fail("CAMPAIGN_ACTIVE", "cannot add recordings to a running campaign", KindConflict)
	}
	// A changed corpus selection invalidates cached seed counts.
	s.statistics.invalidate(c.ID)
	defer s.statistics.invalidate(c.ID)
	added, err := editor.AddRecordingsByFilter(ctx, c.ID, filter.Scheme, filter.Host, filter.Port, filter.PathPrefix)
	if errors.Is(err, model.ErrCampaignNotEditable) {
		return 0, Fail("CAMPAIGN_ACTIVE", "cannot add recordings to a running campaign", KindConflict)
	}
	return added, campaignWriteError(err, "ADD_RECORDINGS_FAILED")
}
