package db

import (
	"context"

	"ffuuzz/internal/model"
	"github.com/jmoiron/sqlx"
)

// Small captures keep the cheap INSERT path; large rows also benefit from staging.
func stageImportedExchanges(entries []model.Exchange) bool {
	if len(entries) >= 1024 {
		return true
	}
	bytes := 0
	for _, exchange := range entries {
		bytes += len(exchange.Request.BodyB64) + len(exchange.Response.BodyB64)
		for _, headers := range []map[string][]string{exchange.Request.Headers, exchange.Response.Headers} {
			for name, values := range headers {
				bytes += len(name)
				for _, value := range values {
					bytes += len(value)
				}
			}
		}
		if bytes >= 256<<10 {
			return true
		}
	}
	return false
}

// Temporary staging has no foreign keys or quota triggers and is dropped with its transaction.
func prepareImportedExchanges(ctx context.Context, tx *sqlx.Tx, session model.RecordingSession) error {
	var maxBytes, maxRows int64
	if err := tx.QueryRowxContext(ctx, `SELECT max_bytes,max_rows FROM storage_budget WHERE id`).Scan(&maxBytes, &maxRows); err != nil {
		return err
	}
	if int64(len(session.Entries)) > maxRows {
		return model.ErrStorageLimit
	}
	if _, err := tx.ExecContext(ctx, `CREATE TEMP TABLE ffuuzz_prepared_exchanges ON COMMIT DROP AS SELECT `+exchangeBatchColumns+` FROM exchanges WITH NO DATA`); err != nil {
		return err
	}
	return copyExchangeRows(ctx, tx, `COPY pg_temp.ffuuzz_prepared_exchanges (`+exchangeBatchColumns+`) FROM STDIN`, session.ID, session.Entries, 0, maxBytes)
}
