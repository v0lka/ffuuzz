package db

import (
	"context"
	"database/sql"
	"errors"

	"ffuuzz/internal/model"
)

// SetKind changes replay interpretation without changing captured exchanges.
func (s *RecordingStore) SetKind(ctx context.Context, id string, kind model.RecordingKind) (_ *model.RecordingSession, storageErr error) {
	defer normalizeStorageError(&storageErr)
	if kind != model.RecordingIndependent && kind != model.RecordingScenario {
		return nil, errors.New("invalid recording kind")
	}
	tx, err := s.db.BeginTxx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	// Match proxy/merge lock ordering and retire a live append bucket on user choice.
	if _, err = tx.ExecContext(ctx, `SELECT id FROM storage_budget WHERE id FOR UPDATE`); err != nil {
		return nil, err
	}
	var row recordingRow
	err = tx.GetContext(ctx, &row, `UPDATE recordings SET kind=$2, appendable=FALSE
	 WHERE id=$1 RETURNING id,schema_version,created_at,target_scheme,target_host,target_port,target_path,entry_count,kind,source`, id, kind)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	session := row.toModel()
	return &session, nil
}
