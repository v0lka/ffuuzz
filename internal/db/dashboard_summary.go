package db

import (
	"context"
	"fmt"
	"time"

	"ffuuzz/internal/model"
)

// RefreshDashboard serializes refreshes without blocking finding writers.
// A first population is ordinary REFRESH; later readers keep the prior snapshot.
func (d *Database) RefreshDashboard(ctx context.Context) (storageErr error) {
	defer normalizeStorageError(&storageErr)
	tx, err := d.DB.BeginTxx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var acquired bool
	if err := tx.GetContext(ctx, &acquired, `SELECT pg_try_advisory_xact_lock(7621766629002)`); err != nil {
		return err
	}
	if !acquired {
		return nil
	}
	var populated bool
	if err := tx.GetContext(ctx, &populated, `SELECT relispopulated FROM pg_class WHERE oid='ffuuzz_dashboard_summary'::regclass`); err != nil {
		return err
	}
	query := `REFRESH MATERIALIZED VIEW ffuuzz_dashboard_summary`
	if populated {
		query = `REFRESH MATERIALIZED VIEW CONCURRENTLY ffuuzz_dashboard_summary`
	}
	if _, err := tx.ExecContext(ctx, query); err != nil {
		return err
	}
	return tx.Commit()
}

func (d *Database) DashboardSummary(ctx context.Context) (_ *model.DashboardSummary, storageErr error) {
	defer
	// This single precomputed row is cheap and should expose the newest refresh.
	normalizeStorageError(&storageErr)

	read := d.DB
	var out model.DashboardSummary
	if err := read.GetContext(ctx, &out, `SELECT recordings,campaigns,active_campaigns,findings,as_of FROM ffuuzz_dashboard_summary WHERE id`); err != nil {
		return nil, err
	}
	out.Source = "materialized_view"
	return &out, nil
}

// The caller owns cancellation and waits for this loop before closing the pool.
func (d *Database) RunDashboardRefresh(ctx context.Context, interval time.Duration) (storageErr error) {
	defer normalizeStorageError(&storageErr)
	if interval < 5*time.Second || interval > time.Hour {
		return fmt.Errorf("dashboard refresh interval is outside limits")
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			refreshCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
			err := d.RefreshDashboard(refreshCtx)
			cancel()
			if err != nil && ctx.Err() == nil {
				d.logger.Warn().Msg("dashboard summary refresh failed; retaining previous snapshot")
			}
		}
	}
}
