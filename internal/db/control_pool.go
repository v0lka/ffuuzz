package db

import (
	"context"
	"database/sql"

	"ffuuzz/internal/config"
	"ffuuzz/internal/model"
	"github.com/jmoiron/sqlx"
	"github.com/lib/pq"
)

// Reserve up to two connections within the configured primary pool budget.
// The minimum two-slot configuration retains one data and one control slot.
func (d *Database) configureControlPool(ctx context.Context, dsn string, pool config.PoolConfig) error {
	reserved := min(2, pool.MaxOpenConns-1)
	connector, err := pq.NewConnector(dsn)
	if err != nil {
		return err
	}
	// Reconnects carry the same owner generation as ordinary application writes.
	d.control = sqlx.NewDb(sql.OpenDB(ownerConnector{connector, d.generation}), "postgres")
	d.control.SetMaxOpenConns(reserved)
	// Share the idle limit too, retaining warm capacity for both lanes when possible.
	reservedIdle := min(reserved, (pool.MaxIdleConns+1)/2)
	d.control.SetMaxIdleConns(reservedIdle)
	d.control.SetConnMaxLifetime(pool.ConnMaxLifetime)
	d.control.SetConnMaxIdleTime(pool.ConnMaxIdleTime)
	d.DB.SetMaxOpenConns(pool.MaxOpenConns - reserved)
	d.DB.SetMaxIdleConns(min(pool.MaxIdleConns-reservedIdle, pool.MaxOpenConns-reserved))
	d.DB.SetConnMaxLifetime(pool.ConnMaxLifetime)
	d.DB.SetConnMaxIdleTime(pool.ConnMaxIdleTime)
	return d.control.PingContext(ctx)
}

// Database owns the reserve; callers receive only bounded receipt capabilities.
func (d *Database) NewOperationStore() *OperationStore {
	control := d.controlDB()
	return &OperationStore{db: d.DB, control: control}
}

// Stop-state reads never borrow a data slot before delivering cancellation.
// This method exposes no command or general-purpose SQL capability.
func (d *Database) CampaignForStop(ctx context.Context, id string) (*model.Campaign, error) {
	return NewCampaignStore(d.controlDB(), d.logger).GetByID(ctx, id)
}

// Migration and maintenance handles have no runtime reserve to consume.
func (d *Database) controlDB() *sqlx.DB {
	if d.control != nil {
		return d.control
	}
	return d.DB
}
