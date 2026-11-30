package db

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/rs/zerolog"
)

// An older live runtime must prevent every schema change by a newer starter.
func TestLiveRuntimeOwnershipPrecedesPendingMigrations(t *testing.T) {
	dsn := migrationFixture(t, 1)
	raw, err := sqlx.Connect("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = raw.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	owner, err := acquireStartupOwnership(ctx, raw, true)
	if err != nil {
		t.Fatal(err)
	}
	guard := &Database{owner: owner}
	defer func() { _ = guard.releaseOwnership() }()
	if maintenance, err := OpenExisting(dsn, zerolog.Nop()); maintenance != nil || err == nil {
		if maintenance != nil {
			_ = maintenance.Close()
		}
		t.Fatal("maintenance silently upgraded an obsolete schema")
	}
	second, err := OpenRuntime(dsn, zerolog.Nop())
	if second != nil || !errors.Is(err, ErrRuntimeOwned) {
		t.Fatal("second runtime was not rejected before initialization", err)
	}
	var version int
	if err := raw.Get(&version, `SELECT version FROM schema_migrations`); err != nil || version != 1 {
		t.Fatal("rejected runtime changed the migration ledger", version, err)
	}
	if _, err := raw.Exec(`SELECT req_schema_hints FROM exchanges LIMIT 0`); err == nil {
		t.Fatal("rejected runtime applied a later migration")
	}
	if err := guard.releaseOwnership(); err != nil {
		t.Fatal(err)
	}
	first, err := OpenRuntime(dsn, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Close() }()
	// Live metadata maintenance must remain available without acquiring schema ownership.
	maintenance, err := OpenExisting(dsn, zerolog.Nop())
	if err != nil {
		t.Fatal("maintenance could not inspect an active database", err)
	}
	if err := maintenance.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	if err := maintenance.Close(); err != nil {
		t.Fatal(err)
	}
	if second, err := OpenRuntime(dsn, zerolog.Nop()); second != nil || !errors.Is(err, ErrRuntimeOwned) {
		t.Fatal("runtime did not retain ownership", err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	restarted, err := OpenRuntime(dsn, zerolog.Nop())
	if err != nil {
		t.Fatal("closed runtime did not release ownership", err)
	}
	defer func() { _ = restarted.Close() }()
}

// A killed owner is fenced immediately, including newly opened pool sessions.
func TestRuntimeLostSessionCannotWriteAfterTakeover(t *testing.T) {
	dsn := migrationFixture(t, 28)
	first, err := OpenRuntime(dsn, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	maintenance, err := OpenExisting(dsn, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = maintenance.Close() }()
	var ownerPID int
	if err = first.owner.GetContext(ctx, &ownerPID, "SELECT pg_backend_pid()"); err != nil {
		t.Fatal(err)
	}
	if _, err = maintenance.DB.ExecContext(ctx, "SELECT pg_terminate_backend($1)", ownerPID); err != nil {
		t.Fatal(err)
	}
	if err = first.CheckOwnership(ctx); !errors.Is(err, ErrRuntimeOwnershipLost) {
		t.Fatalf("lost owner accepted: %v", err)
	}
	// Both pools must fence existing sessions and reconnects after owner loss.
	for _, pool := range []*sqlx.DB{first.DB, first.control} {
		for _, reconnect := range []bool{false, true} {
			if reconnect {
				pool.SetMaxIdleConns(0)
			}
			if _, err = pool.ExecContext(ctx, "UPDATE campaigns SET tests_done=tests_done WHERE false"); err == nil {
				t.Fatal("stale runtime wrote before takeover")
			}
		}
	}
	next, err := OpenRuntime(dsn, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = next.Close() }()
	if next.generation <= first.generation {
		t.Fatal("ownership generation did not advance")
	}
	if _, err = first.DB.ExecContext(ctx, "UPDATE campaigns SET tests_done=tests_done WHERE false"); err == nil {
		t.Fatal("stale runtime wrote after takeover")
	}
	if _, err = first.control.ExecContext(ctx, "UPDATE campaigns SET tests_done=tests_done WHERE false"); err == nil {
		t.Fatal("stale control connection wrote after takeover")
	}
	if _, err = next.DB.ExecContext(ctx, "UPDATE campaigns SET tests_done=tests_done WHERE false"); err != nil {
		t.Fatal("new owner cannot write", err)
	}
}

// A new generation cannot become visible while an earlier protected transaction can commit.
func TestRuntimeTakeoverWaitsForProtectedTransaction(t *testing.T) {
	dsn := migrationFixture(t, 28)
	first, err := OpenRuntime(dsn, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Close() }()
	admin, err := OpenExisting(dsn, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = admin.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	tx, err := first.DB.BeginTxx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err = tx.ExecContext(ctx, "UPDATE campaigns SET tests_done=tests_done WHERE false"); err != nil {
		t.Fatal(err)
	}
	var pid int
	if err = first.owner.GetContext(ctx, &pid, "SELECT pg_backend_pid()"); err != nil {
		t.Fatal(err)
	}
	if _, err = admin.DB.ExecContext(ctx, "SELECT pg_terminate_backend($1)", pid); err != nil {
		t.Fatal(err)
	}
	type started struct {
		db  *Database
		err error
	}
	done := make(chan started, 1)
	go func() { next, err := OpenRuntimeContext(ctx, dsn, zerolog.Nop()); done <- started{next, err} }()
	// Observe the contender waiting on the old transaction, rather than relying on a sleep.
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for waiting := false; !waiting; {
		select {
		case result := <-done:
			if result.db != nil {
				_ = result.db.Close()
			}
			t.Fatalf("takeover did not wait for protected writes: %v", result.err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-ticker.C:
			if err = admin.DB.GetContext(ctx, &waiting, `SELECT EXISTS(SELECT 1 FROM pg_locks blocked JOIN pg_locks held ON held.pid=blocked.pid
   WHERE blocked.locktype='transactionid' AND NOT blocked.granted AND held.locktype='advisory'
   AND held.classid=1774::oid AND held.objid=2494645897::oid AND held.objsubid=1 AND held.granted)`); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case result := <-done:
		if result.err != nil || result.db == nil {
			t.Fatal("takeover failed after old commit", result.err)
		}
		defer func() { _ = result.db.Close() }()
		if result.db.generation <= first.generation {
			t.Fatal("generation did not advance")
		}
	case <-ctx.Done():
		t.Fatal("takeover failed to resume", ctx.Err())
	}
}
