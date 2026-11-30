package db

import (
	"context"
	"errors"
	"time"
)

// Releasing capacity preserves both the Start key and the original Stop identity.
type StartReservationRelease struct {
	Before    time.Time `json:"before"`
	Eligible  int64     `json:"eligible"`
	Released  int64     `json:"released"`
	Remaining int64     `json:"remaining"`
	Applied   bool      `json:"applied"`
}

// One bounded offline batch never replays work or deletes retained receipts.
func (d *Database) ReleaseFailedStartReservations(ctx context.Context, before time.Time, apply bool) (_ *StartReservationRelease, storageErr error) {
	defer normalizeStorageError(&storageErr)
	if before.IsZero() || before.After(time.Now().Add(-24*time.Hour)) {
		return nil, errors.New("before must be at least 24 hours old")
	}
	tx, err := d.DB.BeginTxx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := lockHistoryMaintenance(ctx, tx); err != nil {
		return nil, err
	}
	// The runtime lock excludes accepted executors throughout selection and commit.
	if _, err := tx.ExecContext(ctx, `SELECT id FROM run_control_budget WHERE id FOR UPDATE`); err != nil {
		return nil, err
	}
	const candidates = `FROM run_controls r JOIN operation_requests o ON o.id=r.run_id
 WHERE r.kind='http' AND r.closed AND r.retired_start_id IS NULL
 AND o.run_id=r.run_id::text AND o.resource_id=r.resource_id::text
 AND o.kind IN ('start_campaign','repeat_campaign_run') AND o.status IN ('FAILED','INTERRUPTED')
 AND o.updated_at<$1 AND NOT EXISTS(SELECT 1 FROM campaign_runs WHERE id=r.run_id)`
	result := &StartReservationRelease{Before: before}
	if err := tx.GetContext(ctx, &result.Eligible, `SELECT COUNT(*) `+candidates, before); err != nil {
		return nil, err
	}
	if apply {
		changed, err := tx.ExecContext(ctx, `UPDATE run_controls SET retired_start_id=run_id WHERE id IN
 (SELECT r.id `+candidates+` ORDER BY o.updated_at,r.id LIMIT $2)`, before, maintenanceBatchRows)
		if err != nil {
			return nil, err
		}
		result.Released, err = changed.RowsAffected()
		if err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	result.Applied = apply
	result.Remaining = result.Eligible - result.Released
	return result, nil
}
