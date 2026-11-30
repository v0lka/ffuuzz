package db

import (
	"context"
	"database/sql"
	"fmt"

	"ffuuzz/internal/model"
	"github.com/lib/pq"
)

// Independent bulk reference verifies production streaming order and snapshot contents.
func (s *RecordingStore) readCorpusReference(ctx context.Context, ids []string, limits model.StorageLimits) (_ []model.RecordingSession, storageErr error) {
	defer normalizeStorageError(&storageErr)
	if len(ids) == 0 {
		return []model.RecordingSession{}, nil
	}
	tx, err := s.db.BeginTxx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("begin corpus snapshot: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var bytes, count int64
	if err := tx.QueryRowxContext(ctx, `SELECT COALESCE(SUM(ffuuzz_payload_size(to_jsonb(e))),0),COUNT(*) FROM unnest($1::uuid[]) requested(id) JOIN exchanges e ON e.recording_id=requested.id`, pq.Array(ids)).Scan(&bytes, &count); err != nil {
		return nil, err
	}
	if bytes > limits.CorpusBytes || count > int64(limits.CorpusExchanges) {
		return nil, model.ErrStorageLimit
	}
	out := make([]model.RecordingSession, 0, len(ids))
	const batchSize = 256
	for start := 0; start < len(ids); start += batchSize {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		end := min(start+batchSize, len(ids))
		batch := ids[start:end]
		var recordings []recordingRow
		if err := tx.SelectContext(ctx, &recordings, `SELECT id,schema_version,created_at,target_scheme,target_host,target_port,target_path,entry_count,kind,source FROM recordings WHERE id = ANY($1::uuid[])`, pq.Array(batch)); err != nil {
			return nil, fmt.Errorf("load corpus recordings: %w", err)
		}
		index := make(map[string]int, len(recordings))
		sessions := make([]model.RecordingSession, len(recordings))
		for i, row := range recordings {
			index[row.ID] = i
			sessions[i] = row.toModel()
		}
		rows, err := tx.QueryxContext(ctx, `SELECT id,recording_id,request_id,started_at,duration_ms,req_method,req_path,req_query,req_headers,req_schema_hints,req_body_b64,req_body_truncated,resp_status,resp_headers,resp_body_b64,resp_body_truncated,seq_order FROM exchanges WHERE recording_id = ANY($1::uuid[]) ORDER BY recording_id,seq_order`, pq.Array(batch))
		if err != nil {
			return nil, fmt.Errorf("load corpus exchanges: %w", err)
		}
		for rows.Next() {
			var row exchangeRow
			if err := rows.StructScan(&row); err != nil {
				_ = rows.Close()
				return nil, err
			}
			if i, ok := index[row.RecordingID]; ok {
				sessions[i].Entries = append(sessions[i].Entries, row.toModel(0, s.logger))
			}
		}
		rowErr := rows.Err()
		closeErr := rows.Close()
		if rowErr != nil {
			return nil, rowErr
		}
		if closeErr != nil {
			return nil, closeErr
		}
		for _, id := range batch {
			if i, ok := index[id]; ok {
				out = append(out, sessions[i])
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit corpus snapshot: %w", err)
	}
	return out, nil
}
