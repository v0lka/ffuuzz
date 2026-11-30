package db

import (
	"context"
	"ffuuzz/internal/model"
	"fmt"
)

// Preview never reads private bodies, headers or schema examples merely to drop them.
func (s *RecordingStore) Preview(ctx context.Context, id string, limit int) (_ *model.RecordingSession, storageErr error) {
	defer normalizeStorageError(&storageErr)
	if limit < 1 || limit > 8 {
		return nil, fmt.Errorf("invalid preview limit")
	}
	session, err := s.GetByID(ctx, id, false, 0)
	if err != nil || session == nil {
		return session, err
	}
	var rows []exchangeRow
	if err := s.db.SelectContext(ctx, &rows, `SELECT request_id,started_at,duration_ms,req_method,
	 left(req_path,8192) AS req_path,resp_status
	 FROM exchanges WHERE recording_id=$1 ORDER BY seq_order,id LIMIT $2`, id, limit); err != nil {
		return nil, err
	}
	session.Entries = make([]model.Exchange, len(rows))
	for i, row := range rows {
		session.Entries[i] = row.toModel(0, s.logger)
	}
	return session, nil
}
