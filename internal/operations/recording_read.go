package operations

import (
	"context"
	"errors"

	"ffuuzz/internal/model"
)

const RecordingPreviewBytes = 64 << 10
const RecordingEntryPageSize = 20

// Storage applies row and body bounds before materializing a recording preview.
type RecordingEntryReader interface {
	ReadEntries(context.Context, string, int, int, int) ([]model.Exchange, bool, error)
}

// RecordingEntryPage contains one independently bounded page, never a full history.
type RecordingEntryPage struct {
	RecordingID  string           `json:"recording_id"`
	Items        []model.Exchange `json:"items"`
	Offset       int              `json:"offset"`
	NextOffset   *int             `json:"next_offset,omitempty"`
	MaxBodyBytes int              `json:"max_body_bytes"`
}

// RecordingDetail keeps the legacy small-recording response without unbounded reads.
func (s *RecordingService) RecordingDetail(ctx context.Context, id string, includeEntries bool, maxBodyBytes int) (*model.RecordingSession, error) {
	id, err := NormalizeID(id)
	if err != nil {
		return nil, err
	}
	if maxBodyBytes < 0 || maxBodyBytes > RecordingPreviewBytes {
		return nil, Fail("INVALID_BODY_LIMIT", "max_body_bytes must be between 0 and 65536", KindInvalid)
	}
	if s.cfg.Recordings == nil {
		return nil, Fail("UNAVAILABLE", "recording storage unavailable", KindUnavailable)
	}
	r, err := s.cfg.Recordings.GetByID(ctx, id, false, 0)
	if err != nil {
		return nil, err
	}
	if r == nil {
		return nil, Fail("NOT_FOUND", "recording not found", KindNotFound)
	}
	if includeEntries {
		if maxBodyBytes == 0 {
			maxBodyBytes = RecordingPreviewBytes
		}
		entries, more, err := s.readEntries(ctx, id, MaxPageSize, 0, maxBodyBytes)
		if err != nil {
			return nil, err
		}
		if more {
			return nil, recordingReadLimit()
		}
		r.Entries = entries
	}
	return r, nil
}

// Page validation is shared by every transport, and precedes any storage access.
func (s *RecordingService) RecordingEntries(ctx context.Context, id string, limit, offset, maxBodyBytes int) (*RecordingEntryPage, error) {
	id, err := NormalizeID(id)
	if err != nil {
		return nil, err
	}
	if limit < 1 || limit > MaxPageSize || offset < 0 || offset > MaxPageOffset {
		return nil, Fail("INVALID_PAGINATION", "invalid entry page limits", KindInvalid)
	}
	if maxBodyBytes < 1 || maxBodyBytes > RecordingPreviewBytes {
		return nil, Fail("INVALID_BODY_LIMIT", "max_body_bytes must be between 1 and 65536", KindInvalid)
	}
	if _, err := s.RecordingDetail(ctx, id, false, 0); err != nil {
		return nil, err
	}
	entries, more, err := s.readEntries(ctx, id, limit, offset, maxBodyBytes)
	if err != nil {
		return nil, err
	}
	page := &RecordingEntryPage{RecordingID: id, Items: entries, Offset: offset, MaxBodyBytes: maxBodyBytes}
	if page.Items == nil {
		page.Items = []model.Exchange{}
	}
	if more && offset+len(entries) <= MaxPageOffset {
		next := offset + len(entries)
		page.NextOffset = &next
	}
	return page, nil
}

func (s *RecordingService) readEntries(ctx context.Context, id string, limit, offset, maxBodyBytes int) ([]model.Exchange, bool, error) {
	reader, ok := s.cfg.Recordings.(RecordingEntryReader)
	if !ok {
		return nil, false, Fail("UNAVAILABLE", "bounded recording reads unavailable", KindUnavailable)
	}
	entries, more, err := reader.ReadEntries(ctx, id, limit, offset, maxBodyBytes)
	if errors.Is(err, model.ErrRecordingReadLimit) {
		err = recordingReadLimit()
	}
	return entries, more, err
}

func recordingReadLimit() error {
	return Fail("RECORDING_TOO_LARGE", "recording exceeds preview limits; use the entries page or recording export", KindTooLarge)
}
