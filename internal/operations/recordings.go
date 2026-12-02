package operations

import (
	"context"
	"errors"

	"ffuuzz/internal/model"
)

// RecordingCatalog supplies local listing, streaming export and guarded deletion.
type RecordingCatalog interface {
	List(context.Context, int, int, model.RecordingFilter) ([]model.RecordingSession, error)
	WalkExport(context.Context, model.RecordingFilter, func(model.RecordingSession, *model.Exchange) error) error
	Delete(context.Context, string) (bool, error)
	DeleteByPrefix(context.Context, string, string, int, string) (int64, error)
}

func (s *RecordingService) recordingCatalog() (RecordingCatalog, error) {
	catalog, ok := s.cfg.Recordings.(RecordingCatalog)
	if !ok {
		return nil, Fail("UNAVAILABLE", "recording management unavailable", KindUnavailable)
	}
	return catalog, nil
}

func (s *RecordingService) Recordings(ctx context.Context, in RecordingFilterInput, limit, offset int) ([]model.RecordingSession, error) {
	if err := ValidatePage(limit, offset); err != nil {
		return nil, err
	}
	filter, err := in.Prepare()
	if err != nil {
		return nil, err
	}
	catalog, err := s.recordingCatalog()
	if err != nil {
		return nil, err
	}
	return catalog.List(ctx, limit, offset, filter)
}

func (s *RecordingService) RecordingTree(ctx context.Context) ([]RecordingOrigin, error) {
	if s.cfg.Recordings == nil {
		return nil, Fail("UNAVAILABLE", "recording storage unavailable", KindUnavailable)
	}
	entries, err := s.cfg.Recordings.GetTree(ctx)
	if err != nil {
		return nil, err
	}
	return BuildRecordingTree(ctx, entries)
}

// RecordingTreePage returns local paths for one bounded catalogue page.
type RecordingTreePage struct {
	Items       []RecordingOrigin `json:"items"`
	NextOffset  *int              `json:"next_offset,omitempty"`
	Partial     bool              `json:"partial,omitempty"`
	CountsScope string            `json:"counts_scope"`
}

func (s *RecordingService) RecordingTreePage(ctx context.Context, limit, offset int) (RecordingTreePage, error) {
	page, err := s.readTreePage(ctx, limit, offset)
	if err != nil {
		return RecordingTreePage{}, err
	}
	tree, err := BuildRecordingTree(ctx, page.Entries)
	if err != nil {
		return RecordingTreePage{}, err
	}
	return RecordingTreePage{Items: tree, NextOffset: page.NextOffset, Partial: page.Partial, CountsScope: "page"}, nil
}

func (s *RecordingService) DeleteRecording(ctx context.Context, id string) error {
	id, err := NormalizeID(id)
	if err != nil {
		return err
	}
	catalog, err := s.recordingCatalog()
	if err != nil {
		return err
	}
	deleted, err := catalog.Delete(ctx, id)
	if err != nil {
		return recordingDeleteError(err, "DELETE_FAILED")
	}
	if !deleted {
		return Fail("NOT_FOUND", "recording not found", KindNotFound)
	}
	return nil
}

func (s *RecordingService) DeleteRecordingsByPrefix(ctx context.Context, in RecordingPrefixInput) (int64, error) {
	port, prefix, err := in.prepare()
	if err != nil {
		return 0, err
	}
	catalog, err := s.recordingCatalog()
	if err != nil {
		return 0, err
	}
	n, err := catalog.DeleteByPrefix(ctx, in.Scheme, in.Host, port, prefix)
	return n, recordingDeleteError(err, "DELETE_PREFIX_FAILED")
}

func recordingDeleteError(err error, code string) error {
	if errors.Is(err, model.ErrRecordingsInUse) {
		return Fail("IN_USE", "recordings are referenced by campaigns or findings", KindConflict)
	}
	return storageError(err, code)
}
