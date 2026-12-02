package db

import (
	"context"
	"fmt"

	"ffuuzz/internal/model"
)

const recordingMetadataBytes = 256 << 10

// The page is selected before projection. SQL never sends complete large bodies
// or oversized metadata to Go merely to discard them after decoding.
const recordingEntryPageQuery = `WITH selected AS MATERIALIZED (
 SELECT id FROM exchanges WHERE recording_id=$1 AND ($5='' OR request_id=$5)
 ORDER BY seq_order,id LIMIT $2 OFFSET $3
), bounded AS (
 SELECT e.*, (COALESCE(octet_length(req_headers::text),0)+COALESCE(octet_length(resp_headers::text),0)+
 COALESCE(octet_length(req_schema_hints::text),0)+COALESCE(octet_length(req_path),0)+
 COALESCE(octet_length(req_query),0)+COALESCE(octet_length(req_method),0)+COALESCE(octet_length(request_id),0)) > $6 AS oversized
 FROM exchanges e JOIN selected ON e.id=selected.id
)
SELECT id,recording_id,started_at,duration_ms,seq_order,resp_status,req_force_query,oversized,
 CASE WHEN oversized THEN '' ELSE request_id END AS request_id,
 CASE WHEN oversized THEN '' ELSE req_method END AS req_method,
 CASE WHEN oversized THEN '' ELSE req_path END AS req_path,
 CASE WHEN oversized THEN '' ELSE req_query END AS req_query,
 CASE WHEN oversized THEN NULL ELSE req_headers END AS req_headers,
 CASE WHEN oversized THEN NULL ELSE req_schema_hints END AS req_schema_hints,
 CASE WHEN oversized THEN NULL ELSE resp_headers END AS resp_headers,
 left(req_body_b64,$4) AS req_body_b64,
 (req_body_truncated OR length(req_body_b64)>$4) AS req_body_truncated,
 left(resp_body_b64,$4) AS resp_body_b64,
 (resp_body_truncated OR length(resp_body_b64)>$4) AS resp_body_truncated
FROM bounded ORDER BY seq_order,id`

type recordingEntryRow struct {
	exchangeRow
	Oversized bool `db:"oversized"`
}

// ReadEntries returns a lookahead flag while retaining at most one extra bounded row.
func (s *RecordingStore) ReadEntries(ctx context.Context, id string, limit, offset, maxBodyBytes int) ([]model.Exchange, bool, error) {
	if limit < 1 || limit > 50 || offset < 0 || offset > 1000000 || maxBodyBytes < 1 || maxBodyBytes > 64<<10 {
		return nil, false, fmt.Errorf("invalid recording page bounds")
	}
	rows, err := s.readRecordingEntryRows(ctx, id, limit+1, offset, maxBodyBytes, "")
	if err != nil {
		return nil, false, err
	}
	more := len(rows) > limit
	// The lookahead proves existence; its payload belongs to the next page.
	if more {
		rows = rows[:limit]
	}
	entries, err := s.recordingEntries(rows, maxBodyBytes)
	return entries, more, err
}

// cURL selects at most two requests to detect ambiguous IDs without loading history.
func (s *RecordingStore) CURLExchanges(ctx context.Context, id, requestID string, index int) ([]model.Exchange, error) {
	if index < -1 || index > 1000000 || len(requestID) > 4096 {
		return nil, fmt.Errorf("invalid exchange selector")
	}
	limit, offset := 2, 0
	if index >= 0 {
		limit, offset = 1, index
	}
	rows, err := s.readRecordingEntryRows(ctx, id, limit, offset, 8<<20, requestID)
	if err != nil {
		return nil, err
	}
	return s.recordingEntries(rows, 8<<20)
}

func (s *RecordingStore) readRecordingEntryRows(ctx context.Context, id string, limit, offset, maxBodyBytes int, requestID string) (_ []recordingEntryRow, storageErr error) {
	defer normalizeStorageError(&storageErr)
	var rows []recordingEntryRow
	encodedBytes := ((maxBodyBytes + 2) / 3) * 4
	if err := s.db.SelectContext(ctx, &rows, recordingEntryPageQuery, id, limit, offset, encodedBytes, requestID, recordingMetadataBytes); err != nil {
		return nil, fmt.Errorf("read recording entries: %w", err)
	}
	return rows, nil
}

// Validate only rows returned to the caller; SQL has already bounded their allocation.
func (s *RecordingStore) recordingEntries(rows []recordingEntryRow, maxBodyBytes int) ([]model.Exchange, error) {
	entries := make([]model.Exchange, len(rows))
	for i, row := range rows {
		if row.Oversized {
			return nil, model.ErrRecordingReadLimit
		}
		entries[i] = row.toModel(maxBodyBytes, s.logger)
	}
	return entries, nil
}
