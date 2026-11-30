package db

import (
	"context"
	"net/url"
	"os"
	"testing"
	"time"

	"ffuuzz/internal/config"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

func TestLiveReplicaWatermarkLagAndUnavailableFallback(t *testing.T) {
	dsn := os.Getenv("FFUUZZ_FIX_REPLICA_DSN")
	if dsn == "" {
		t.Skip("disposable physical standby required")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Hostname() != "127.0.0.1" || u.Path != "/ffuuzz_fixes_acceptance" {
		t.Fatal("dedicated local standby required")
	}
	d := performanceDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := d.ConfigureReadReplica(ctx, dsn, config.DefaultPoolConfig()); err != nil {
		t.Fatal(err)
	}
	r := d.router
	// Wait for a real standby to apply the primary's current WAL position.
	for r.selectDB(ctx) != r.replica {
		if ctx.Err() != nil {
			t.Fatal("standby never caught up", ctx.Err())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := r.replica.ExecContext(ctx, `SELECT pg_wal_replay_pause()`); err != nil {
		t.Fatal(err)
	}
	defer r.replica.ExecContext(context.Background(), `SELECT pg_wal_replay_resume()`) //nolint:errcheck // Disposable fixture is stopped after the test suite.
	var paused bool
	for !paused {
		if err := r.replica.GetContext(ctx, &paused, `SELECT pg_is_wal_replay_paused()`); err != nil {
			t.Fatal(err)
		}
	}
	id := uuid.NewString()
	if _, err := d.DB.ExecContext(ctx, `INSERT INTO campaigns(id,name) VALUES($1,'replica acceptance')`, id); err != nil {
		t.Fatal(err)
	}
	defer d.DB.ExecContext(context.Background(), `DELETE FROM campaigns WHERE id=$1`, id) //nolint:errcheck // Fixture cleanup.
	if r.selectDB(ctx) != r.primary {
		t.Fatal("stale standby was used")
	}
	if _, err := r.replica.ExecContext(ctx, `SELECT pg_wal_replay_resume()`); err != nil {
		t.Fatal(err)
	}
	for r.selectDB(ctx) != r.replica {
		if ctx.Err() != nil {
			t.Fatal("standby failed to recover", ctx.Err())
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Closing the standby connection simulates loss after successful configuration.
	if err := r.replica.Close(); err != nil {
		t.Fatal(err)
	}
	if r.selectDB(ctx) != r.primary {
		t.Fatal("unavailable standby was used")
	}
	store := d.NewFindingStore(zerolog.Nop())
	if _, err := store.Count(ctx); err != nil {
		t.Fatal("primary fallback failed", err)
	}
}
