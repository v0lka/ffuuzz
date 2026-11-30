package db

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"

	"ffuuzz/internal/model"
	"github.com/jmoiron/sqlx"
)

// Temporary rows belong only to this transaction and disappear on commit or rollback.
func stageRunInputs(ctx context.Context, tx *sqlx.Tx, digest string, visit func(func(model.RecordingSession) error) error) error {
	// Bound staging independently of headroom; final triggers enforce the live quota.
	var maxBytes, maxRows int64
	if err := tx.QueryRowxContext(ctx, `SELECT max_bytes,max_rows FROM storage_budget WHERE id`).Scan(&maxBytes, &maxRows); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `CREATE TEMP TABLE ffuuzz_prepared_run_inputs(ordinal INTEGER NOT NULL,payload BYTEA NOT NULL) ON COMMIT DROP`); err != nil {
		return err
	}
	stmt, err := tx.PrepareContext(ctx, `COPY pg_temp.ffuuzz_prepared_run_inputs(ordinal,payload) FROM STDIN`)
	if err != nil {
		return err
	}
	defer func() { _ = stmt.Close() }()

	// COPY buffers a protocol chunk; Go encodes only the current session at a time.
	hash := sha256.New()
	var bytes, ordinal int64
	err = visit(func(session model.RecordingSession) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if ordinal >= maxRows {
			return model.ErrStorageLimit
		}
		payload, err := json.Marshal(session)
		if err != nil {
			return err
		}
		if int64(len(payload)) > maxBytes-bytes {
			return model.ErrStorageLimit
		}
		sum := sha256.Sum256(payload)
		_, _ = hash.Write(sum[:])
		if _, err := stmt.ExecContext(ctx, ordinal, payload); err != nil {
			return err
		}
		bytes += int64(len(payload))
		ordinal++
		return nil
	})
	if err != nil {
		return err
	}
	if ordinal == 0 || hex.EncodeToString(hash.Sum(nil)) != digest {
		return errors.New("saved corpus digest mismatch")
	}
	// Finish COPY before issuing any ordinary query on this connection.
	if _, err := stmt.ExecContext(ctx); err != nil {
		return err
	}
	return stmt.Close()
}
