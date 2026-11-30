package db

import (
	"context"
	"database/sql"
	"time"

	"ffuuzz/internal/model"

	"github.com/jmoiron/sqlx"
)

// StorageUsage preserves the data-budget fields and names the independent lanes.
type StorageUsage = model.StorageUsage
type StorageBudgetUsage = model.StorageBudgetUsage

// One statement observes all three budgets without taking writer quota locks.
func (d *Database) StorageUsage(ctx context.Context) (StorageUsage, error) {
	var usage StorageUsage
	err := d.DB.GetContext(ctx, &usage, `SELECT s.used_bytes,s.used_rows,s.max_bytes,s.max_rows,
 c.used_bytes AS "control_operations.used_bytes",c.used_rows AS "control_operations.used_rows",
 c.max_bytes AS "control_operations.max_bytes",c.max_rows AS "control_operations.max_rows",
 r.used_rows AS "run_controls.used_rows",r.max_rows AS "run_controls.max_rows"
 FROM storage_budget s CROSS JOIN control_budget c CROSS JOIN run_control_budget r
 WHERE s.id AND c.id AND r.id`)
	return usage, err
}

func (d *Database) ConfigureStorage(ctx context.Context, l model.StorageLimits) (storageErr error) {
	defer normalizeStorageError(&storageErr)
	if err := l.Validate(); err != nil {
		return err
	}
	_, err := d.DB.ExecContext(ctx, `UPDATE storage_budget SET max_bytes=$1,max_rows=$2 WHERE id`, l.DatabaseBytes, l.DatabaseRows)
	return err
}

// CompactHistory is explicit maintenance, never automatic evidence deletion.
// Idempotency keys and operation outcomes survive; only bulky result previews
// and expired historical metadata are removed. Findings and recordings remain.
func (d *Database) CompactHistory(ctx context.Context, before time.Time) (storageErr error) {
	defer normalizeStorageError(&storageErr)
	for _, step := range []struct {
		query   string
		control bool
	}{
		{`DELETE FROM baseline_snapshots WHERE (campaign_id,request_key) IN
 (SELECT campaign_id,request_key FROM baseline_snapshots WHERE expires_at<$1 AND measured_at<$1 ORDER BY expires_at,campaign_id,request_key LIMIT $2)`, false},
		{`DELETE FROM crawl_jobs WHERE id IN
 (SELECT id FROM crawl_jobs WHERE updated_at<$1 AND status IN ('STOPPED','FINISHED','FAILED') ORDER BY updated_at,id LIMIT $2)`, false},
		{`UPDATE operation_requests SET result='null'::jsonb WHERE id IN
 (SELECT id FROM operation_requests WHERE updated_at<$1 AND status IN ('COMPLETED','FAILED','INTERRUPTED') AND result<>'null'::jsonb ORDER BY updated_at,id LIMIT $2)`, true},
	} {
		// Each commit releases the quota; completed batches remain valid on cancellation.
		for {
			n, err := maintenanceBatch(ctx, d.DB, step.control, func(tx *sqlx.Tx) (int64, error) {
				result, err := tx.ExecContext(ctx, step.query, before, maintenanceBatchRows)
				if err != nil {
					return 0, err
				}
				return result.RowsAffected()
			})
			if err != nil {
				return err
			}
			if n < maintenanceBatchRows {
				break
			}
		}
	}
	return nil
}

// Shared bounds keep housekeeping transactions smaller than the retained history.
const maintenanceBatchRows = 128
const maintenanceBatchBytes = 4 << 20

// Lock budgets before selecting candidates, so the following statement sees current eligibility.
func maintenanceBatch(ctx context.Context, db *sqlx.DB, control bool, apply func(*sqlx.Tx) (int64, error)) (int64, error) {
	tx, err := db.BeginTxx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SELECT id FROM storage_budget WHERE id FOR UPDATE`); err != nil {
		return 0, err
	}
	if control {
		if _, err := tx.ExecContext(ctx, `SELECT id FROM control_budget WHERE id FOR UPDATE`); err != nil {
			return 0, err
		}
	}
	n, err := apply(tx)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return n, nil
}
