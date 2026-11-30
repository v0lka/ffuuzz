package operations

import (
	"context"

	"github.com/google/uuid"

	"ffuuzz/internal/model"
)

// Creation requires seeds; editing can explicitly clear the selection.
// Both paths validate the complete selection before one metadata-only read.
func (s *CampaignService) campaignRecordings(ctx context.Context, ids []string, required bool) ([]string, string, error) {
	if required && (len(ids) == 0 || len(ids) > 1000) {
		return nil, "", Fail("NO_RECORDINGS", "recording_ids must contain at most 1000 IDs and cannot be empty on creation", KindInvalid)
	}
	selected := make([]string, len(ids))
	seen := make(map[string]bool, len(ids))
	for i, id := range ids {
		parsed, err := uuid.Parse(id)
		if err != nil || seen[parsed.String()] {
			return nil, "", Fail("INVALID_RECORDINGS", "recording IDs must be distinct valid UUIDs", KindInvalid)
		}
		selected[i] = parsed.String()
		seen[selected[i]] = true
	}
	if s.cfg.Recordings == nil {
		return nil, "", Fail("UNAVAILABLE", "recording storage unavailable", KindUnavailable)
	}
	if len(selected) == 0 {
		return selected, "", nil
	}
	records, err := s.cfg.Recordings.GetByIDs(ctx, selected)
	if err != nil {
		return nil, "", storageError(err, "CHECK_FAILED")
	}
	byID := make(map[string]model.RecordingSession, len(records))
	for _, rec := range records {
		byID[rec.ID] = rec
	}
	for _, id := range selected {
		if _, ok := byID[id]; !ok {
			return nil, "", Fail("RECORDING_NOT_FOUND", "recording not found: "+id, KindNotFound)
		}
	}
	return selected, byID[selected[0]].Target.Origin(), nil
}
