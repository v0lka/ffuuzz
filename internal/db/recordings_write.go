package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"

	"ffuuzz/internal/model"
)

// Upsert inserts a RecordingSession. If the session ID already exists, it is skipped (idempotent).
// Returns true if inserted, false if skipped.
func (s *RecordingStore) Upsert(ctx context.Context, sess model.RecordingSession) (_ bool, storageErr error) {
	defer normalizeStorageError(&storageErr)
	tx, err := s.db.BeginTxx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return false, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // rollback after commit returns sql.ErrTxDone

	inserted, err := s.upsertRecording(ctx, tx, sess)
	if err != nil || !inserted {
		return inserted, err
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit: %w", err)
	}
	return true, nil
}

// The caller owns the transaction so captures can publish their provenance atomically.
func (s *RecordingStore) upsertRecording(ctx context.Context, tx *sqlx.Tx, sess model.RecordingSession) (bool, error) {
	sess = model.ImportedRecording(sess)

	// Serialize and upload large imports before the first retained-table write locks the quota.
	staged := stageImportedExchanges(sess.Entries)
	if staged {
		var exists bool
		if err := tx.GetContext(ctx, &exists, `SELECT EXISTS(SELECT 1 FROM recordings WHERE id=$1)`, sess.ID); err != nil {
			return false, fmt.Errorf("check imported recording: %w", err)
		}
		if exists {
			return false, nil
		}
		if err := prepareImportedExchanges(ctx, tx, sess); err != nil {
			return false, fmt.Errorf("prepare imported exchanges: %w", err)
		}
	}

	// PostgreSQL arbitrates concurrent imports; only the winner writes exchanges.
	result, err := tx.ExecContext(ctx, `
  INSERT INTO recordings (id, schema_version, created_at, target_scheme, target_host, target_port, target_path, entry_count, kind, source)
  VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) ON CONFLICT (id) DO NOTHING`,
		sess.ID, sess.SchemaVersion, sess.CreatedAt,
		sess.Target.Scheme, sess.Target.Host, sess.Target.Port, sess.Target.Path, len(sess.Entries), sess.Kind, sess.Source)
	if err != nil {
		return false, fmt.Errorf("insert recording: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("recording insert result: %w", err)
	}
	if affected == 0 {
		return false, nil
	}

	if staged {
		// The parent and every exchange commit together with exact statement-level accounting.
		if _, err := tx.ExecContext(ctx, `INSERT INTO exchanges (`+exchangeBatchColumns+`) SELECT `+exchangeBatchColumns+` FROM pg_temp.ffuuzz_prepared_exchanges`); err != nil {
			return false, fmt.Errorf("publish imported exchanges: %w", err)
		}
	} else {
		if err := s.insertExchanges(ctx, tx, sess.ID, sess.Entries, 0); err != nil {
			return false, err
		}
	}

	return true, nil
}

// Delete removes an unreferenced recording and its exchanges.
func (s *RecordingStore) Delete(ctx context.Context, id string) (_ bool, storageErr error) {
	defer normalizeStorageError(&storageErr)
	n, err := s.deleteRecordings(ctx, `DELETE FROM recordings WHERE id = $1`, id)
	return n > 0, err
}

// Foreign keys protect both campaign seeds and finding evidence atomically,
// including concurrent links. A failed statement deletes no matching rows.
func (s *RecordingStore) deleteRecordings(ctx context.Context, query string, args ...any) (int64, error) {
	res, err := s.db.ExecContext(ctx, query, args...)
	if err != nil {
		var state interface{ SQLState() string }
		if errors.As(err, &state) && state.SQLState() == "23503" {
			err = errors.Join(model.ErrRecordingsInUse, err)
		}
		return 0, fmt.Errorf("delete recordings: %w", err)
	}
	return res.RowsAffected()
}

// FindOrAppend looks up an existing recording by (scheme, host, port, path).
// If found, it appends the new exchanges; otherwise it creates a new recording.
// Returns the recording ID, whether a new recording was created, and any error.
func (s *RecordingStore) FindOrAppend(ctx context.Context, sess model.RecordingSession) (_ string, _ bool, storageErr error) {
	defer normalizeStorageError(&storageErr)
	tx, err := s.db.BeginTxx(ctx, nil)
	if err != nil {
		return "", false, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // rollback after commit returns sql.ErrTxDone
	if _, err := tx.ExecContext(ctx, `SELECT id FROM storage_budget WHERE id FOR UPDATE`); err != nil {
		return "", false, err
	}

	// Try to find existing recording by endpoint key, lock row for update
	var existingID string
	var existingCount int
	err = tx.QueryRowxContext(ctx, `
		SELECT id, entry_count FROM recordings
		WHERE target_scheme = $1 AND target_host = $2 AND target_port = $3 AND target_path = $4
		 AND appendable
		FOR UPDATE`,
		sess.Target.Scheme, sess.Target.Host, sess.Target.Port, sess.Target.Path,
	).Scan(&existingID, &existingCount)

	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", false, fmt.Errorf("find recording: %w", err)
	}

	if errors.Is(err, sql.ErrNoRows) {
		newID := uuid.New().String()
		_, err = tx.ExecContext(ctx, `
			INSERT INTO recordings (id, schema_version, created_at, target_scheme, target_host, target_port, target_path, entry_count, kind, source, appendable)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'independent', 'proxy', TRUE)`,
			newID, sess.SchemaVersion, sess.CreatedAt,
			sess.Target.Scheme, sess.Target.Host, sess.Target.Port, sess.Target.Path,
			len(sess.Entries),
		)
		if err != nil {
			return "", false, fmt.Errorf("insert recording: %w", err)
		}

		if err := s.insertExchanges(ctx, tx, newID, sess.Entries, 0); err != nil {
			return "", false, err
		}

		if err := tx.Commit(); err != nil {
			return "", false, fmt.Errorf("commit: %w", err)
		}
		return newID, true, nil
	}

	// Append to existing recording
	if err := s.insertExchanges(ctx, tx, existingID, sess.Entries, existingCount); err != nil {
		return "", false, err
	}

	_, err = tx.ExecContext(ctx, `
		UPDATE recordings SET entry_count = entry_count + $1, created_at = GREATEST(created_at, $2)
		WHERE id = $3`,
		len(sess.Entries), sess.CreatedAt, existingID,
	)
	if err != nil {
		return "", false, fmt.Errorf("update recording: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return "", false, fmt.Errorf("commit: %w", err)
	}
	return existingID, false, nil
}

// insertExchanges inserts exchanges into a transaction with seq_order starting from seqStart.
func (s *RecordingStore) insertExchanges(ctx context.Context, tx *sqlx.Tx, recordingID string, entries []model.Exchange, seqStart int) error {
	if len(entries) >= 16 {
		return s.copyExchanges(ctx, tx, recordingID, entries, seqStart)
	}
	for i, ex := range entries {
		reqHeaders, err := json.Marshal(ex.Request.Headers)
		if err != nil {
			return fmt.Errorf("marshal request headers for exchange %d: %w", i, err)
		}
		respHeaders, err := json.Marshal(ex.Response.Headers)
		if err != nil {
			return fmt.Errorf("marshal response headers for exchange %d: %w", i, err)
		}
		// Store OpenAPI schema hints in the exchange's JSONB field.
		schemaHints, err := json.Marshal(ex.Request.SchemaHints)
		if err != nil {
			return fmt.Errorf("marshal request schema hints for exchange %d: %w", i, err)
		}

		_, err = tx.ExecContext(ctx, `
			INSERT INTO exchanges (recording_id, request_id, started_at, duration_ms,
				req_method, req_path, req_query, req_headers, req_schema_hints, req_body_b64, req_body_truncated,
				resp_status, resp_headers, resp_body_b64, resp_body_truncated, seq_order, req_force_query)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17)`,
			recordingID, ex.RequestID, ex.StartedAt, ex.DurationMs,
			ex.Request.Method, ex.Request.Path, ex.Request.Query,
			reqHeaders, schemaHints, ex.Request.BodyB64, ex.Request.BodyTruncated,
			ex.Response.Status,
			respHeaders, ex.Response.BodyB64, ex.Response.BodyTruncated,
			seqStart+i, ex.Request.ForceQuery,
		)
		if err != nil {
			return fmt.Errorf("insert exchange %d: %w", i, err)
		}
	}
	return nil
}

// DeleteByPrefix atomically deletes unreferenced recordings matching an origin
// and literal path prefix. Any campaign or finding reference rejects the batch.
func (s *RecordingStore) DeleteByPrefix(ctx context.Context, scheme, host string, port int, pathPrefix string) (_ int64, storageErr error) {
	defer normalizeStorageError(&storageErr)
	where := `target_scheme = $1 AND target_host = $2 AND target_port = $3`
	args := []any{scheme, host, port}
	if pathPrefix != "" {
		where += ` AND target_path LIKE $4 ESCAPE '\'`
		args = append(args, escapeLikePrefix(pathPrefix)+"%")
	}
	return s.deleteRecordings(ctx, `DELETE FROM recordings WHERE `+where, args...)
}
