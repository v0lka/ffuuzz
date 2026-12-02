package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"ffuuzz/internal/app"
	"ffuuzz/internal/autopilot"
	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/config"
	"ffuuzz/internal/db"
	"ffuuzz/internal/logging"
	"ffuuzz/internal/operations"
	"github.com/DATA-DOG/go-sqlmock"
	"github.com/jmoiron/sqlx"
)

type autopilotRetentionStore struct {
	contract.Store
	compact func(context.Context, time.Time, int) (int, error)
}

func (s autopilotRetentionStore) Compact(ctx context.Context, before time.Time, limit int) (int, error) {
	return s.compact(ctx, before, limit)
}

// Fake lifecycle ports keep the composed runtime off the network.
type autopilotRetentionComponent struct{}

func (autopilotRetentionComponent) BeginShutdown()                       {}
func (autopilotRetentionComponent) Close(context.Context) error          { return nil }
func (autopilotRetentionComponent) StartReproduceWorker(context.Context) {}
func (autopilotRetentionComponent) StopAll(context.Context) error        { return nil }
func (autopilotRetentionComponent) Shutdown(context.Context) error       { return nil }
func (autopilotRetentionComponent) ListenAndServe() error                { panic("unexpected listener") }

type autopilotRetentionClose func() error

func (f autopilotRetentionClose) Close() error { return f() }

// Recovery remains fatal; one failed compaction batch only defers reclamation.
func TestAutopilotStartupRecoveryAndMaintenancePolicy(t *testing.T) {
	for _, mode := range []string{"success", "recovery failure", "maintenance failure"} {
		t.Run(mode, func(t *testing.T) {
			sqlDB, mock, err := sqlmock.New()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = sqlDB.Close() }()
			private := errors.New("PRIVATE_STARTUP_STORAGE_CANARY")
			mock.ExpectBegin()
			mock.ExpectExec("SELECT id FROM storage_budget WHERE id FOR UPDATE").WillReturnResult(sqlmock.NewResult(0, 1))
			recovery := mock.ExpectQuery(regexp.QuoteMeta("SELECT id,octet_length(document::text) AS bytes,"))
			if mode == "recovery failure" {
				recovery.WillReturnError(private)
				mock.ExpectRollback()
			} else {
				recovery.WillReturnRows(sqlmock.NewRows([]string{"id", "bytes", "outstanding", "attempts"}))
				mock.ExpectCommit()
				mock.ExpectBegin()
				mock.ExpectExec("SELECT id FROM storage_budget WHERE id FOR UPDATE").WillReturnResult(sqlmock.NewResult(0, 1))
				compaction := mock.ExpectQuery(regexp.QuoteMeta("SELECT s.id,s.task_id,octet_length(s.content) AS bytes")).WithArgs(sqlmock.AnyArg(), 100)
				if mode == "maintenance failure" {
					compaction.WillReturnError(private)
					mock.ExpectRollback()
				} else {
					compaction.WillReturnRows(sqlmock.NewRows([]string{"id", "task_id", "bytes"}))
					mock.ExpectCommit()
				}
			}
			var diagnostic bytes.Buffer
			b := runtimeBuilder{cfg: config.DefaultConfig(), logger: logging.New(&diagnostic), storage: runtimeStorage{database: &db.Database{DB: sqlx.NewDb(sqlDB, "sqlmock")}}}
			defer func() {
				if b.components.Autopilot != nil {
					_ = b.components.Autopilot.Close(context.Background())
				}
			}()
			err = b.prepareAutopilot(context.Background())
			if mode == "recovery failure" {
				if err == nil || err.Error() != "application initialization failed" {
					t.Fatal("recovery failure did not stop startup")
				}
			} else if err != nil {
				t.Fatal("best-effort maintenance prevented startup", err)
			}
			if bytes.Contains(diagnostic.Bytes(), []byte("PRIVATE_")) {
				t.Fatal("startup exposed a private storage error")
			}
			if mode != "success" {
				var entry map[string]any
				if err := json.Unmarshal(diagnostic.Bytes(), &entry); err != nil {
					t.Fatal(err)
				}
				stage, level := "recovery", "error"
				if mode == "maintenance failure" {
					stage, level = "snapshot_compaction", "warn"
				}
				if entry["stage"] != stage || entry["level"] != level || entry["category"] != "FAILED" {
					t.Fatal("startup diagnostic policy changed", entry)
				}
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// A full batch cannot turn one maintenance pass into an unbounded drain.
func TestAutopilotSnapshotCompactionTimeoutAndCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var diagnostic bytes.Buffer
		logger := logging.New(&diagnostic)
		calls := 0
		store := autopilotRetentionStore{compact: func(ctx context.Context, before time.Time, limit int) (int, error) {
			calls++
			deadline, ok := ctx.Deadline()
			if !ok || time.Until(deadline) != 10*time.Second || limit != 100 || before.After(time.Now()) {
				t.Error("maintenance bounds changed")
			}
			<-ctx.Done()
			return limit, errors.New("PRIVATE_COMPACTION_CANARY")
		}}
		compactAutopilotSnapshots(context.Background(), store, logger)
		var entry map[string]any
		if err := json.Unmarshal(diagnostic.Bytes(), &entry); err != nil {
			t.Fatal(err)
		}
		if entry["category"] != "TIMEOUT" || entry["stage"] != "snapshot_compaction" || entry["component"] != "autopilot" || entry["level"] != "warn" || bytes.Contains(diagnostic.Bytes(), []byte("PRIVATE_")) {
			t.Fatal("unsafe maintenance diagnostics", entry)
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		compactAutopilotSnapshots(ctx, store, logger)
		if calls != 1 {
			t.Fatal("canceled maintenance started work or drained another batch", calls)
		}
	})
}

// Real transport wiring must join retention through runtime cancellation and drain.
func TestAutopilotRetentionRefreshWiringAndRuntimeDrain(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		name := "disabled"
		if enabled {
			name = "enabled"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				sqlDB, mock, err := sqlmock.New()
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = sqlDB.Close() }()
				// Existing input retention runs at startup and on the same minute ticks.
				for range 3 {
					mock.ExpectBegin()
					mock.ExpectExec("SELECT id FROM storage_budget WHERE id FOR UPDATE").WillReturnResult(sqlmock.NewResult(0, 1))
					mock.ExpectQuery("SELECT run_id FROM campaign_run_inputs").WillReturnRows(sqlmock.NewRows([]string{"run_id"}))
					mock.ExpectCommit()
				}
				var diagnostic bytes.Buffer
				logger := logging.New(&diagnostic)
				entered, canceled, release, finished := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
				unblock := sync.OnceFunc(func() { close(release) })
				defer unblock()
				var calls, ownerChecks atomic.Int32
				store := autopilotRetentionStore{compact: func(ctx context.Context, before time.Time, limit int) (int, error) {
					n := calls.Add(1)
					deadline, ok := ctx.Deadline()
					if !ok || time.Until(deadline) != 10*time.Second || limit != 100 || before.After(time.Now()) {
						t.Error("periodic maintenance bounds changed")
					}
					if n == 1 {
						return 0, errors.New("PRIVATE_RETRY_CANARY")
					}
					close(entered)
					<-ctx.Done()
					close(canceled)
					<-release
					close(finished)
					return 0, ctx.Err()
				}}
				service, err := autopilot.New(store, func(context.Context) error { ownerChecks.Add(1); return nil })
				if err != nil {
					t.Fatal(err)
				}
				cfg := config.DefaultConfig()
				cfg.AutopilotEnabled = enabled
				cfg.ReadScaling.DashboardRefresh = 0
				database := &db.Database{DB: sqlx.NewDb(sqlDB, "sqlmock")}
				b := runtimeBuilder{cfg: cfg, logger: logger, storage: runtimeStorage{database: database, campaigns: db.NewCampaignStore(database.DB, logger)}, execution: runtimeExecution{autopilotTasks: service}}
				ops := operations.NewEphemeral(operations.Config{})
				defer func() { _ = ops.Close(context.Background()) }()
				if err := b.prepareTransports(context.Background(), nil, nil, ops, true, &bytes.Buffer{}); err != nil {
					t.Fatal(err)
				}
				stub := autopilotRetentionComponent{}
				c := b.components
				c.Group = nil
				c.Autopilot, c.Operations, c.Engine = service, ops, stub
				c.Proxy, c.Traffic, c.GRPC, c.Capture, c.Crawler, c.Resolver = stub, stub, stub, stub, stub, stub
				c.Ownership = func(context.Context) error { return nil }
				c.Protocol = func(ctx context.Context) error { <-ctx.Done(); return nil }
				databaseClosed := make(chan struct{})
				c.Database = autopilotRetentionClose(func() error {
					select {
					case <-finished:
					default:
						t.Error("database closed before compaction drained")
					}
					close(databaseClosed)
					return nil
				})
				runtime, err := app.New(c, 30*time.Second)
				if err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				done := make(chan error, 1)
				go func() { done <- runtime.Run(ctx) }()
				synctest.Wait()
				time.Sleep(time.Minute)
				synctest.Wait()
				if calls.Load() != 1 {
					t.Fatal("retention was not wired as one batch per tick", calls.Load())
				}
				time.Sleep(time.Minute)
				synctest.Wait()
				select {
				case <-entered:
				default:
					t.Fatal("failed maintenance was not retried")
				}
				cancel()
				synctest.Wait()
				select {
				case <-canceled:
				default:
					t.Fatal("runtime cancellation did not reach compaction")
				}
				select {
				case <-databaseClosed:
					t.Fatal("database closed during compaction drain")
				case err := <-done:
					t.Fatal("runtime returned during compaction drain", err)
				default:
				}
				unblock()
				if err := <-done; err != nil {
					t.Fatal(err)
				}
				if calls.Load() != 2 || ownerChecks.Load() != 2 || bytes.Contains(diagnostic.Bytes(), []byte("PRIVATE_")) {
					t.Fatal("retention bypassed service ownership or leaked errors", calls.Load(), ownerChecks.Load())
				}
				if err := mock.ExpectationsWereMet(); err != nil {
					t.Fatal(err)
				}
			})
		})
	}
}
