package db

import (
	"context"
	"encoding/json"
	"fmt"

	"ffuuzz/internal/model"
	"github.com/jmoiron/sqlx"
)

// Both publication paths share one field order for COPY and INSERT SELECT.
const exchangeBatchColumns = `recording_id,request_id,started_at,duration_ms,req_method,req_path,req_query,req_headers,req_schema_hints,req_body_b64,req_body_truncated,resp_status,resp_headers,resp_body_b64,resp_body_truncated,seq_order,req_force_query`

// COPY streams through lib/pq's bounded protocol buffer inside the caller's
// transaction. A failed row or cancellation rolls back the whole recording;
// neither entry_count nor a partial session is committed. Small live captures
// retain their ordinary INSERT path; larger imports avoid one RTT per exchange.
func (s *RecordingStore) copyExchanges(ctx context.Context, tx *sqlx.Tx, id string, entries []model.Exchange, seqStart int) error {
	return copyExchangeRows(ctx, tx, `COPY exchanges (`+exchangeBatchColumns+`) FROM STDIN`, id, entries, seqStart, 0)
}

// The optional cap rejects inputs whose raw string fields already exceed the entire quota.
func copyExchangeRows(ctx context.Context, tx *sqlx.Tx, query, id string, entries []model.Exchange, seqStart int, maxBytes int64) error {
	// All identifiers are static; values still pass through the COPY protocol.
	stmt, err := tx.PrepareContext(ctx, query)
	if err != nil {
		return fmt.Errorf("prepare exchange batch: %w", err)
	}
	defer func() { _ = stmt.Close() }()
	var bytes int64
	for i, ex := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		req, err := json.Marshal(ex.Request.Headers)
		if err != nil {
			return err
		}
		hints, err := json.Marshal(ex.Request.SchemaHints)
		if err != nil {
			return err
		}
		resp, err := json.Marshal(ex.Response.Headers)
		if err != nil {
			return err
		}
		// Encoded JSON can contain extra HTML escapes; do not mistake them for retained bytes.
		bytes += int64(len(id)) + int64(len(ex.RequestID)) + int64(len(ex.Request.Method)) + int64(len(ex.Request.Path)) + int64(len(ex.Request.Query)) + int64(len(ex.Request.BodyB64)) + int64(len(ex.Response.BodyB64))
		if maxBytes > 0 && bytes > maxBytes {
			return model.ErrStorageLimit
		}
		_, err = stmt.ExecContext(ctx, id, ex.RequestID, ex.StartedAt, ex.DurationMs, ex.Request.Method, ex.Request.Path, ex.Request.Query, string(req), string(hints), ex.Request.BodyB64, ex.Request.BodyTruncated, ex.Response.Status, string(resp), ex.Response.BodyB64, ex.Response.BodyTruncated, seqStart+i, ex.Request.ForceQuery)
		if err != nil {
			return fmt.Errorf("copy exchange %d: %w", i, err)
		}
	}
	if _, err = stmt.ExecContext(ctx); err != nil {
		return fmt.Errorf("flush exchange batch: %w", err)
	}
	if err = stmt.Close(); err != nil {
		return fmt.Errorf("close exchange batch: %w", err)
	}
	return nil
}
