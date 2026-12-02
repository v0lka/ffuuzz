package db

import (
	"context"
	"fmt"
	"time"

	"ffuuzz/internal/config"
	"github.com/jmoiron/sqlx"
)

// Only bounded heavy reads use this router. Writes, jobs, artifacts, reports,
// signature checks and direct finding lookups always use the primary pool.
type readRouter struct {
	primary, replica *sqlx.DB
	identity         string
}

// ConfigureReadReplica never runs migrations or prepares write-side queries there.
func (d *Database) ConfigureReadReplica(ctx context.Context, dsn string, pool config.PoolConfig) (storageErr error) {
	defer normalizeStorageError(&storageErr)
	if dsn == "" {
		return nil
	}
	if d.router != nil {
		return fmt.Errorf("read replica is already configured")
	}
	if err := pool.Validate(); err != nil {
		return err
	}
	var identity string
	if err := d.DB.GetContext(ctx, &identity, `SELECT instance_id::text FROM ffuuzz_database_identity WHERE id`); err != nil {
		return fmt.Errorf("primary database identity unavailable")
	}
	replica, err := sqlx.Open("postgres", dsn)
	if err != nil {
		return fmt.Errorf("read replica configuration is invalid")
	}
	replica.SetMaxOpenConns(pool.MaxOpenConns)
	replica.SetMaxIdleConns(pool.MaxIdleConns)
	replica.SetConnMaxLifetime(pool.ConnMaxLifetime)
	replica.SetConnMaxIdleTime(pool.ConnMaxIdleTime)
	// Refuse a wrong database or a promoted writable server at configuration time.
	var valid bool
	if err := replica.GetContext(ctx, &valid, `SELECT pg_is_in_recovery() AND instance_id::text=$1 FROM ffuuzz_database_identity WHERE id`, identity); err != nil || !valid {
		_ = replica.Close()
		return fmt.Errorf("read replica must be a physical standby of this database")
	}
	d.router = &readRouter{primary: d.DB, replica: replica, identity: identity}
	return nil
}

// Compare the replica with a fresh primary WAL watermark on every routed read.
// A lagging, promoted, unrelated or unavailable replica falls back immediately.
func (r *readRouter) selectDB(ctx context.Context) *sqlx.DB {
	if r == nil || r.replica == nil {
		return nil
	}
	probe, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	var watermark string
	if err := r.primary.GetContext(probe, &watermark, `SELECT pg_current_wal_lsn()::text`); err != nil {
		return r.primary
	}
	var ready bool
	err := r.replica.GetContext(probe, &ready, `SELECT pg_is_in_recovery() AND instance_id::text=$1
 AND COALESCE(pg_last_wal_replay_lsn()>=$2::pg_lsn,FALSE)
 FROM ffuuzz_database_identity WHERE id`, r.identity, watermark)
	if err != nil || !ready {
		return r.primary
	}
	return r.replica
}

func (s *FindingStore) readDB(ctx context.Context) *sqlx.DB {
	if s.router != nil {
		if db := s.router.selectDB(ctx); db != nil {
			return db
		}
	}
	return s.db
}

// Retry idempotent reads on the primary if the standby fails after its probe.
// Caller cancellation never starts another query, and standby work is bounded.
func (s *FindingStore) readGet(ctx context.Context, dest any, query string, args ...any) error {
	selected := s.readDB(ctx)
	if selected == s.db {
		return selected.GetContext(ctx, dest, query, args...)
	}
	readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	err := selected.GetContext(readCtx, dest, query, args...)
	cancel()
	if err != nil && ctx.Err() == nil {
		return s.db.GetContext(ctx, dest, query, args...)
	}
	return err
}

func (s *FindingStore) readSelect(ctx context.Context, dest any, query string, args ...any) error {
	selected := s.readDB(ctx)
	if selected == s.db {
		return selected.SelectContext(ctx, dest, query, args...)
	}
	readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	err := selected.SelectContext(readCtx, dest, query, args...)
	cancel()
	if err != nil && ctx.Err() == nil {
		return s.db.SelectContext(ctx, dest, query, args...)
	}
	return err
}
