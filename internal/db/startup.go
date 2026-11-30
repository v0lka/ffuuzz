package db

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jmoiron/sqlx"
)

const runtimeOwnershipLock int64 = 7621766629001

type startupMode uint8

const (
	migrateDatabase startupMode = iota
	runtimeDatabase
	existingDatabase
)

// ErrRuntimeOwned rejects a second runtime before it can change the schema.
var ErrRuntimeOwned = errors.New("another FFUUZZ runtime already owns this database")

// Only fixed stages, context sentinels and validated SQLSTATE codes cross the log boundary.
func safeStartupError(stage string, cause error) error {
	for _, sentinel := range []error{ErrRuntimeOwned, ErrLegacyAnalysisTooLarge, context.Canceled, context.DeadlineExceeded} {
		if errors.Is(cause, sentinel) {
			return fmt.Errorf("%s: %w", stage, sentinel)
		}
	}
	var state interface{ SQLState() string }
	if errors.As(cause, &state) {
		code := state.SQLState()
		valid := len(code) == 5
		for _, c := range code {
			valid = valid && (c >= '0' && c <= '9' || c >= 'A' && c <= 'Z')
		}
		if valid {
			return fmt.Errorf("%s (SQLSTATE %s)", stage, code)
		}
	}
	return errors.New(stage + " failed")
}

// Runtime starts fail immediately; short-lived maintenance starts wait within ctx.
func acquireStartupOwnership(ctx context.Context, database *sqlx.DB, runtime bool) (*sqlx.Conn, error) {
	conn, err := database.Connx(ctx)
	if err != nil {
		return nil, err
	}
	if runtime {
		var acquired bool
		err = conn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock($1)`, runtimeOwnershipLock).Scan(&acquired)
		if err == nil && !acquired {
			err = ErrRuntimeOwned
		}
	} else {
		_, err = conn.ExecContext(ctx, `SELECT pg_advisory_lock($1)`, runtimeOwnershipLock)
	}
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

// Release on the same SQL session before returning it to the pool.
func (d *Database) releaseOwnership() error {
	// Transfer the retained session once, without holding the pointer lock during SQL.
	d.ownerMu.Lock()
	d.ownerClosing = true
	probe := d.ownerProbe
	owner := d.owner
	d.owner = nil
	d.ownerMu.Unlock()
	// A bounded in-flight probe must finish before its SQL session is released.
	if probe != nil {
		<-probe.done
	}
	if owner == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err := owner.ExecContext(ctx, `SELECT pg_advisory_unlock($1)`, runtimeOwnershipLock)
	return errors.Join(err, owner.Close())
}
