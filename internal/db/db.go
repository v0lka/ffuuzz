// Package db provides PostgreSQL-backed storage for recordings, campaigns, findings, and artifacts.
package db

import (
	"context"
	"embed"
	"errors"
	"ffuuzz/internal/config"
	"fmt"
	"sync"
	"time"

	"database/sql"
	"github.com/golang-migrate/migrate/v4/database/postgres"
	"github.com/lib/pq"

	"github.com/golang-migrate/migrate/v4"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/jmoiron/sqlx"
	"github.com/rs/zerolog"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// Database wraps a sqlx.DB connection and provides migration support.
type Database struct {
	DB     *sqlx.DB
	logger zerolog.Logger

	// This immutable set is released before the connection pool is closed.
	reads        *preparedReads
	router       *readRouter
	owner        *sqlx.Conn
	ownerPool    *sqlx.DB
	control      *sqlx.DB
	ownerMu      sync.RWMutex
	generation   int64
	ownerProbe   *ownershipProbe
	ownerClosing bool
}

// Open connects to PostgreSQL and runs pending migrations.
func Open(dsn string, logger zerolog.Logger, pools ...config.PoolConfig) (*Database, error) {
	return openDatabase(context.Background(), dsn, logger, migrateDatabase, pools...)
}

// OpenRuntime reserves the database before migrations and keeps ownership until Close.
func OpenRuntime(dsn string, logger zerolog.Logger, pools ...config.PoolConfig) (*Database, error) {
	return openDatabase(context.Background(), dsn, logger, runtimeDatabase, pools...)
}

// OpenExisting lets maintenance inspect a live database without running schema changes.
func OpenExisting(dsn string, logger zerolog.Logger, pools ...config.PoolConfig) (*Database, error) {
	return openDatabase(context.Background(), dsn, logger, existingDatabase, pools...)
}

// OpenRuntimeContext allows signals and caller deadlines to cancel every startup phase.
func OpenRuntimeContext(ctx context.Context, dsn string, logger zerolog.Logger, pools ...config.PoolConfig) (*Database, error) {
	return openDatabase(ctx, dsn, logger, runtimeDatabase, pools...)
}

func openDatabase(parent context.Context, dsn string, logger zerolog.Logger, mode startupMode, pools ...config.PoolConfig) (*Database, error) {
	// The whole startup is bounded independently of individual SQL operations.
	startup, stopStartup := context.WithTimeout(parent, 2*time.Minute)
	defer stopStartup()
	if err := startup.Err(); err != nil {
		return nil, err
	}
	pool := config.DefaultPoolConfig()
	if len(pools) > 0 {
		pool = pools[0]
	}
	if err := pool.Validate(); err != nil {
		return nil, err
	}
	db, err := sqlx.Open("postgres", dsn)
	if err != nil {
		return nil, safeStartupError("connect to database", err)
	}
	db.SetMaxOpenConns(pool.MaxOpenConns)
	db.SetMaxIdleConns(pool.MaxIdleConns)
	db.SetConnMaxLifetime(pool.ConnMaxLifetime)
	db.SetConnMaxIdleTime(pool.ConnMaxIdleTime)
	ctx, cancel := context.WithTimeout(startup, 10*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, safeStartupError("connect to database", err)
	}

	d := &Database{DB: db, logger: logger}
	// Existing-database maintenance never attempts DDL behind a running owner's back.
	if mode != existingDatabase {
		d.owner, err = acquireStartupOwnership(ctx, db, mode == runtimeDatabase)
		if err != nil {
			_ = db.Close()
			return nil, safeStartupError("reserve database", err)
		}
		if err := d.runMigrations(startup, dsn); err != nil {
			_ = d.Close()
			return nil, safeStartupError("run migrations", err)
		}
		if mode == runtimeDatabase {
			ownerCtx, stopOwner := context.WithTimeout(startup, 10*time.Second)
			err := d.configureOwnership(ownerCtx, dsn)
			if err == nil {
				err = d.configureControlPool(ownerCtx, dsn, pool)
			}
			stopOwner()
			if err != nil {
				_ = d.Close()
				return nil, safeStartupError("initialize database ownership", err)
			}
			db = d.DB
		}
		// Reuse the guard session for prepared reads after a short-lived migration.
		if mode != runtimeDatabase {
			if err := d.releaseOwnership(); err != nil {
				_ = d.Close()
				return nil, safeStartupError("release database reservation", err)
			}
		}
	}

	// Migration time must not consume the separate preparation deadline.
	prepareCtx, prepareCancel := context.WithTimeout(startup, 10*time.Second)
	d.reads, err = newPreparedReads(prepareCtx, db)
	prepareCancel()
	if err != nil {
		_ = d.Close()
		return nil, safeStartupError("prepare database reads", err)
	}

	return d, nil
}

func (d *Database) runMigrations(parent context.Context, dsn string) (resultErr error) {
	ctx, cancel := context.WithTimeout(parent, 90*time.Second)
	defer cancel()
	defer func() {
		if ctx.Err() != nil && resultErr != nil {
			resultErr = ctx.Err()
		}
	}()
	src, err := iofs.New(migrationsFS, "migrations")
	if err != nil {
		return fmt.Errorf("create migration source: %w", err)
	}

	// Closing only this transport cancels even library calls using Background.
	connector, err := pq.NewConnector(dsn)
	if err != nil {
		_ = src.Close()
		return err
	}
	connector.Dialer(migrationDialer{parent: ctx})
	pool := sql.OpenDB(connector)
	pool.SetMaxOpenConns(1)
	defer func() { _ = pool.Close() }()
	if _, err = pool.ExecContext(ctx, "SET statement_timeout='30s'; SET lock_timeout='2s'"); err != nil {
		_ = src.Close()
		return err
	}
	// Inspect legacy evidence before the driver reserves this pool's only connection.
	if err := preflightLearningHistory(ctx, pool); err != nil {
		_ = src.Close()
		return err
	}
	driver, err := postgres.WithInstance(pool, &postgres.Config{StatementTimeout: 30 * time.Second})
	if err != nil {
		_ = src.Close()
		return err
	}
	m, err := migrate.NewWithInstance("iofs", src, "postgres", driver)
	if err != nil {
		_ = src.Close()
		_ = driver.Close()
		return err
	}
	defer func() {
		sourceErr, databaseErr := m.Close()
		if sourceErr != nil || databaseErr != nil {
			d.logger.Warn().Msg("close migration resources failed")
		}
	}()

	if err := m.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("migrate up: %w", err)
	}

	d.logger.Info().Msg("database migrations applied")
	return nil
}

// Ping checks database connectivity.
func (d *Database) Ping(ctx context.Context) (storageErr error) {
	defer normalizeStorageError(&storageErr)
	if err := d.CheckOwnership(ctx); err != nil {
		return err
	}
	return d.DB.PingContext(ctx)
}

// Close closes the database connection.
func (d *Database) Close() (storageErr error) {
	defer
	// Finish statement cleanup even when another close operation fails.
	normalizeStorageError(&storageErr)

	var err error
	if d.reads != nil {
		err = d.reads.close()
	}
	if d.router != nil && d.router.replica != nil {
		err = errors.Join(err, d.router.replica.Close())
	}
	// Drain both generation-fenced pools before relinquishing runtime ownership.
	if d.control != nil {
		err = errors.Join(err, d.control.Close())
	}
	err = errors.Join(err, d.DB.Close())
	err = errors.Join(err, d.releaseOwnership())
	if d.ownerPool != nil {
		err = errors.Join(err, d.ownerPool.Close())
	}
	return err
}
