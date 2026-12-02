package db

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strconv"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/lib/pq"
)

var ErrRuntimeOwnershipLost = errors.New("database runtime ownership lost")

// SQL owns the probe deadline; shorter observers cancel only their own wait.
const ownershipProbeTimeout = 5 * time.Second

// Each new or reconnected pool session retains this runtime's immutable generation.
type ownerConnector struct {
	driver.Connector
	generation int64
}

func (c ownerConnector) Connect(ctx context.Context) (_ driver.Conn, storageErr error) {
	defer normalizeStorageError(&storageErr)
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	if _, err = conn.(driver.ExecerContext).ExecContext(ctx,
		"SELECT set_config('ffuuzz.runtime_generation', '"+strconv.FormatInt(c.generation, 10)+"', false)", nil); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

// The retained advisory-lock session assigns the generation after migrations.
func (d *Database) configureOwnership(ctx context.Context, dsn string) error {
	if err := d.owner.QueryRowContext(ctx, `UPDATE runtime_owner SET generation=generation+1,
 backend_pid=pg_backend_pid(),backend_start=(SELECT backend_start FROM pg_stat_activity WHERE pid=pg_backend_pid())
 WHERE id RETURNING generation`).Scan(&d.generation); err != nil {
		return err
	}
	connector, err := pq.NewConnector(dsn)
	if err != nil {
		return err
	}
	d.ownerPool = d.DB
	d.DB = sqlx.NewDb(sql.OpenDB(ownerConnector{connector, d.generation}), "postgres")
	return nil
}

type ownershipProbe struct {
	done chan struct{}
	err  error
}

// Coalesce probes and let observers cancel only their wait, never the pinned session.
func (d *Database) CheckOwnership(ctx context.Context) (storageErr error) {
	defer normalizeStorageError(&storageErr)
	if err := ctx.Err(); err != nil {
		return err
	}
	d.ownerMu.Lock()
	if d.generation == 0 {
		d.ownerMu.Unlock()
		return nil
	}
	if d.owner == nil || d.ownerClosing {
		d.ownerMu.Unlock()
		return ErrRuntimeOwnershipLost
	}
	probe := d.ownerProbe
	if probe == nil {
		probe = &ownershipProbe{done: make(chan struct{})}
		d.ownerProbe = probe
		go d.probeOwnership(probe, d.owner, d.generation)
	}
	d.ownerMu.Unlock()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-probe.done:
		return probe.err
	}
}

// The database owns the SQL deadline; genuine session failure remains fatal.
func (d *Database) probeOwnership(probe *ownershipProbe, owner *sqlx.Conn, generation int64) {
	ctx, cancel := context.WithTimeout(context.Background(), ownershipProbeTimeout)
	defer cancel()
	var valid bool
	err := owner.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pg_locks
 WHERE locktype='advisory' AND classid=1774::oid AND objid=2494645897::oid AND objsubid=1
 AND granted AND mode='ExclusiveLock' AND pid=pg_backend_pid()
 AND database=(SELECT oid FROM pg_database WHERE datname=current_database()))
 AND EXISTS(SELECT 1 FROM runtime_owner WHERE id AND generation=$1 AND backend_pid=pg_backend_pid())`, generation).Scan(&valid)
	if err != nil || !valid {
		probe.err = ErrRuntimeOwnershipLost
	}
	d.ownerMu.Lock()
	d.ownerProbe = nil
	close(probe.done)
	d.ownerMu.Unlock()
}
