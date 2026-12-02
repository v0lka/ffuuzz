package db

import "context"

// HasActiveWork is a bounded exit-warning projection, never permission to skip draining.
func (d *Database) HasActiveWork(ctx context.Context) (active bool, storageErr error) {
	defer normalizeStorageError(&storageErr)
	err := d.DB.GetContext(ctx, &active, `SELECT
 EXISTS(SELECT 1 FROM browser_capture_sessions WHERE status IN ('starting','running','stopping','flushing')) OR
 EXISTS(SELECT 1 FROM run_controls WHERE NOT closed) OR
 EXISTS(SELECT 1 FROM operation_requests WHERE status IN ('QUEUED','RUNNING')) OR
 EXISTS(SELECT 1 FROM analysis_jobs WHERE status IN ('queued','running')) OR
 EXISTS(SELECT 1 FROM finding_analysis_runs WHERE status='running') OR
 EXISTS(SELECT 1 FROM llm_reports WHERE status IN ('queued','running')) OR
 EXISTS(SELECT 1 FROM findings WHERE reproduce_status IN ('ENQUEUED','RUNNING')) OR
 EXISTS(SELECT 1 FROM autopilot_tasks WHERE document->'task'->>'state' IN ('planning','running','stopping'))`)
	return active, err
}
