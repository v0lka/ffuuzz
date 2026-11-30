package db

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
)

func startReservationDatabase(t *testing.T, version uint) *Database {
	t.Helper()
	raw, err := sqlx.Connect("postgres", migrationFixture(t, version))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	return &Database{DB: raw}
}

func retainedStart(t *testing.T, d *Database, kind, status string, at time.Time) operations.Operation {
	t.Helper()
	o := controlReceipt(kind)
	o.RunID, o.CreatedAt, o.UpdatedAt = o.ID, at, at
	ledger := NewOperationStore(d.DB)
	if _, created, err := ledger.Claim(context.Background(), o); err != nil || !created {
		t.Fatal("Start admission failed", created, err)
	}
	if status != o.Status {
		o.Status = status
		if err := ledger.Update(context.Background(), o); err != nil {
			t.Fatal(err)
		}
	}
	return o
}

func TestLiveReleaseFailedStartReservationsPreservesReceipts(t *testing.T) {
	d := startReservationDatabase(t, 48)
	ctx := context.Background()
	old, cutoff := time.Now().Add(-72*time.Hour), time.Now().Add(-48*time.Hour)
	failed := retainedStart(t, d, "start_campaign", "FAILED", old)
	repeated := retainedStart(t, d, "repeat_campaign_run", "INTERRUPTED", old)
	retainedStart(t, d, "start_campaign", "FAILED", time.Now())
	pending := retainedStart(t, d, "start_campaign", "QUEUED", old)
	active := retainedStart(t, d, "start_campaign", "QUEUED", old)
	retainedStart(t, d, "start_campaign", "COMPLETED", old)
	// A closed row alone never proves that its operation has settled.
	if _, err := d.DB.Exec(`UPDATE run_controls SET closed=TRUE WHERE run_id=$1`, pending.RunID); err != nil {
		t.Fatal(err)
	}
	withRun := retainedStart(t, d, "start_campaign", "FAILED", old)
	if _, err := d.DB.Exec(`INSERT INTO campaigns(id,name) VALUES($1,'retained run')`, withRun.ResourceID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DB.Exec(`INSERT INTO campaign_runs(id,campaign_id,status,created_at,seed,config_version,algorithm_version,config,recording_ids)
 VALUES($1,$2,'FAILED',now(),1,1,'fixture','{}','[]')`, withRun.RunID, withRun.ResourceID); err != nil {
		t.Fatal(err)
	}
	controls := d.NewRunControlStore()
	stop, err := controls.Request(ctx, "http", failed.ResourceID, failed.RunID)
	if err != nil || stop == nil || !stop.Closed {
		t.Fatal(stop, err)
	}
	// The existing public operation lookup must keep the exact Stop wire value.
	s, err := operations.New(operations.Config{Ledger: NewOperationStore(d.DB), RunControls: controls, CancelRun: func(model.RunControl) {}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	stopBefore, err := s.Operation(ctx, stop.ID)
	if err != nil {
		t.Fatal(err)
	}
	preview, err := d.ReleaseFailedStartReservations(ctx, cutoff, false)
	if err != nil || preview.Applied || preview.Eligible != 2 || preview.Released != 0 || preview.Remaining != 2 {
		t.Fatal("incorrect preview", preview, err)
	}
	before, err := d.StorageUsage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// All quota lanes can be full; retirement creates no new journal payload.
	for _, query := range []string{
		`UPDATE storage_budget SET max_rows=used_rows,max_bytes=GREATEST(used_bytes,1)`,
		`UPDATE control_budget SET max_rows=GREATEST(used_rows,1),max_bytes=GREATEST(used_bytes,1)`,
		`UPDATE run_control_budget SET max_rows=used_rows`,
	} {
		if _, err := d.DB.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	result, err := d.ReleaseFailedStartReservations(ctx, cutoff, true)
	if err != nil || !result.Applied || result.Released != 2 || result.Remaining != 0 {
		t.Fatal("retirement failed at full quotas", result, err)
	}
	after, err := d.StorageUsage(ctx)
	if err != nil || after.RunControls.Rows != before.RunControls.Rows-2 || after.Bytes != before.Bytes || after.Rows != before.Rows {
		t.Fatal("retirement changed evidence or miscounted quota", after, err)
	}
	for _, o := range []operations.Operation{failed, repeated} {
		retained, err := controls.ForRun(ctx, "http", o.ResourceID, o.RunID)
		if err != nil || retained == nil || !retained.Closed {
			t.Fatal("Stop identity lost", retained, err)
		}
		// A new candidate ID with the same key returns the old terminal receipt.
		retry := o
		retry.ID = uuid.NewString()
		retry.RunID = retry.ID
		original, created, err := NewOperationStore(d.DB).Claim(ctx, retry)
		if err != nil || created || original.ID != o.ID || original.Status != o.Status {
			t.Fatal("retirement reopened Start", original, created, err)
		}
	}
	again, err := controls.Request(ctx, "http", failed.ResourceID, failed.RunID)
	if err != nil || *again != *stop {
		t.Fatal("Stop retry changed its receipt", again, err)
	}
	raw, _ := json.Marshal(again)
	if strings.Contains(string(raw), "retired_start_id") {
		t.Fatal("private retirement metadata escaped Stop")
	}
	stopAfter, err := s.Operation(ctx, stop.ID)
	beforeWire, _ := json.Marshal(stopBefore)
	afterWire, _ := json.Marshal(stopAfter)
	if err != nil || string(beforeWire) != string(afterWire) {
		t.Fatal("old Stop operation lookup changed", err)
	}
	second, err := d.ReleaseFailedStartReservations(ctx, cutoff, true)
	if err != nil || second.Released != 0 || second.Eligible != 0 {
		t.Fatal("repeated maintenance released twice", second, err)
	}
	// Neither live cancellation nor old Stop reads may wait for quota writers.
	locked, err := d.DB.BeginTxx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = locked.Rollback() }()
	for _, table := range []string{"storage_budget", "control_budget", "run_control_budget"} {
		if _, err := locked.Exec(`SELECT id FROM ` + table + ` WHERE id FOR UPDATE`); err != nil {
			t.Fatal(err)
		}
	}
	for _, o := range []operations.Operation{active, failed} {
		bounded, cancel := context.WithTimeout(ctx, time.Second)
		got, err := controls.Request(bounded, "http", o.ResourceID, o.RunID)
		cancel()
		if err != nil || got == nil || (o.ID == active.ID && !got.Requested) {
			t.Fatal("quota lock blocked Stop", got, err)
		}
	}
	if err := locked.Rollback(); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DB.Exec(`UPDATE storage_budget SET max_rows=1000000,max_bytes=1073741824`); err != nil {
		t.Fatal(err)
	}
	// Freed reservation capacity admits another new Start once data space exists.
	retainedStart(t, d, "start_campaign", "QUEUED", time.Now())
	assertBatchQuota(t, d)
}

func TestLiveRetiredStartMigrationAndDeletion(t *testing.T) {
	d := startReservationDatabase(t, 47)
	ctx := context.Background()
	old, cutoff := time.Now().Add(-72*time.Hour), time.Now().Add(-48*time.Hour)
	o := retainedStart(t, d, "start_campaign", "FAILED", old)
	for _, file := range []string{"048_retired_start_reservations.up.sql", "048_retired_start_reservations.down.sql", "048_retired_start_reservations.up.sql"} {
		raw, err := migrationsFS.ReadFile("migrations/" + file)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.DB.Exec(string(raw)); err != nil {
			t.Fatal(file, err)
		}
		var used int64
		if err := d.DB.Get(&used, `SELECT used_rows FROM run_control_budget WHERE id`); err != nil || used != 1 {
			t.Fatal("migration changed retained reservation accounting", file, used, err)
		}
		if strings.HasSuffix(file, ".up.sql") {
			if result, err := d.ReleaseFailedStartReservations(ctx, cutoff, true); err != nil || result.Released != 1 {
				t.Fatal(result, err)
			}
		}
	}
	// A retired receipt cannot be reopened, reassigned or attached to a late run.
	for _, query := range []string{
		`UPDATE run_controls SET retired_start_id=NULL WHERE run_id=$1`,
		`UPDATE run_controls SET closed=FALSE WHERE run_id=$1`,
		`UPDATE run_controls SET resource_id=gen_random_uuid() WHERE run_id=$1`,
	} {
		if _, err := d.DB.Exec(query, o.RunID); err == nil {
			t.Fatal("retired identity was mutable", query)
		}
	}
	if _, err := d.DB.Exec(`INSERT INTO campaigns(id,name) VALUES($1,'late run')`, o.ResourceID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DB.Exec(`INSERT INTO campaign_runs(id,campaign_id,status,created_at,seed,config_version,algorithm_version,config,recording_ids)
 VALUES($1,$2,'STARTING',now(),1,1,'fixture','{}','[]')`, o.RunID, o.ResourceID); err == nil {
		t.Fatal("late actual run reused a retired reservation")
	}
	// Explicit parent removal deletes its receipt without decrementing quota twice.
	if _, err := d.DB.Exec(`DELETE FROM operation_requests WHERE id=$1`, o.ID); err != nil {
		t.Fatal(err)
	}
	var used, rows int64
	if err := d.DB.QueryRow(`SELECT used_rows,(SELECT COUNT(*) FROM run_controls) FROM run_control_budget WHERE id`).Scan(&used, &rows); err != nil || used != 0 || rows != 0 {
		t.Fatal("parent deletion lost quota accounting", used, rows, err)
	}
	assertBatchQuota(t, d)
}

func TestLiveReleaseFailedStartReservationsOfflineAndBounded(t *testing.T) {
	d := startReservationDatabase(t, 48)
	ctx := context.Background()
	old, cutoff := time.Now().Add(-72*time.Hour), time.Now().Add(-48*time.Hour)
	for range maintenanceBatchRows + 2 {
		retainedStart(t, d, "start_campaign", "FAILED", old)
	}
	owner, err := d.DB.Connx(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = owner.Close() }()
	if _, err := owner.ExecContext(ctx, `SELECT pg_advisory_lock($1)`, runtimeOwnershipLock); err != nil {
		t.Fatal(err)
	}
	for _, apply := range []bool{false, true} {
		if _, err := d.ReleaseFailedStartReservations(ctx, cutoff, apply); !errors.Is(err, ErrRuntimeOwned) {
			t.Fatal("maintenance ignored the runtime owner", err)
		}
	}
	if _, err := owner.ExecContext(ctx, `SELECT pg_advisory_unlock($1)`, runtimeOwnershipLock); err != nil {
		t.Fatal(err)
	}
	for _, want := range []int64{maintenanceBatchRows, 2, 0} {
		result, err := d.ReleaseFailedStartReservations(ctx, cutoff, true)
		if err != nil || result.Released != want {
			t.Fatal("incorrect bounded batch", result, err)
		}
	}
	var used, actual int64
	if err := d.DB.QueryRow(`SELECT used_rows,(SELECT COUNT(*) FROM run_controls WHERE retired_start_id IS NULL) FROM run_control_budget WHERE id`).Scan(&used, &actual); err != nil || used != actual || used != 0 {
		t.Fatal("reservation quota drift", used, actual, err)
	}
}

func TestLiveRetiredStartRollbackRefusesInsufficientCapacity(t *testing.T) {
	d := startReservationDatabase(t, 48)
	ctx := context.Background()
	old, cutoff := time.Now().Add(-72*time.Hour), time.Now().Add(-48*time.Hour)
	for range 2 {
		retainedStart(t, d, "start_campaign", "FAILED", old)
	}
	if _, err := d.ReleaseFailedStartReservations(ctx, cutoff, true); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DB.Exec(`UPDATE run_control_budget SET max_rows=1`); err != nil {
		t.Fatal(err)
	}
	script, err := migrationsFS.ReadFile("migrations/048_retired_start_reservations.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := d.DB.Connx(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.ExecContext(ctx, string(script)); err == nil {
		t.Fatal("rollback silently exceeded or raised the old quota")
	}
	// A failed explicit migration transaction must be rolled back on that connection.
	if _, err := conn.ExecContext(ctx, `ROLLBACK`); err != nil {
		t.Fatal(err)
	}
	var used, maxRows, retained int64
	if err := conn.QueryRowxContext(ctx, `SELECT used_rows,max_rows,(SELECT COUNT(*) FROM run_controls WHERE retired_start_id IS NOT NULL) FROM run_control_budget`).Scan(&used, &maxRows, &retained); err != nil || used != 0 || maxRows != 1 || retained != 2 {
		t.Fatal("failed rollback changed quota or receipts", used, maxRows, retained, err)
	}
}
