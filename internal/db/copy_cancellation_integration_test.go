package db

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"net"
	"os"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/jmoiron/sqlx"
	"github.com/lib/pq"
	"github.com/rs/zerolog"
)

// Hold the driver's cancellation watcher until database/sql has entered rollback.
// This deterministically schedules the race without replacing PostgreSQL or COPY.
type copyCancellationGate struct {
	watcherDone, rollbackEntered chan struct{}
	used                         atomic.Bool
	releaseOnce, rollbackOnce    sync.Once
}

func (g *copyCancellationGate) release() { g.releaseOnce.Do(func() { close(g.watcherDone) }) }

type copyCancellationContext struct {
	context.Context
	done <-chan struct{}
}

func (c copyCancellationContext) Done() <-chan struct{} { return c.done }
func (c copyCancellationContext) Err() error {
	select {
	case <-c.done:
		return c.Context.Err()
	default:
		return nil
	}
}

// Preserve pq's optional interfaces; only the first transaction watcher is gated.
type copyPQConnection interface {
	driver.Conn
	driver.ConnBeginTx
	driver.ConnPrepareContext
	driver.ExecerContext
	driver.QueryerContext
	driver.Pinger
	driver.SessionResetter
	driver.Validator
}

type copyGatedConnector struct {
	driver.Connector
	gate *copyCancellationGate
}

func (c copyGatedConnector) Connect(ctx context.Context) (driver.Conn, error) {
	connection, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return copyGatedConnection{connection.(copyPQConnection), c.gate}, nil
}

type copyGatedConnection struct {
	copyPQConnection
	gate *copyCancellationGate
}

func (c copyGatedConnection) BeginTx(ctx context.Context, options driver.TxOptions) (driver.Tx, error) {
	if ctx.Done() == nil || c.gate.used.Swap(true) {
		return c.copyPQConnection.BeginTx(ctx, options)
	}
	tx, err := c.copyPQConnection.BeginTx(copyCancellationContext{ctx, c.gate.watcherDone}, options)
	if err != nil {
		return nil, err
	}
	return copyGatedTransaction{tx, c.gate}, nil
}

type copyGatedTransaction struct {
	driver.Tx
	gate *copyCancellationGate
}

func (tx copyGatedTransaction) Rollback() error {
	tx.gate.rollbackOnce.Do(func() { close(tx.gate.rollbackEntered) })
	return tx.Tx.Rollback()
}

// Failure cleanup may close only sockets created by this test's connector.
type copySocketTracker struct {
	net.Dialer
	mu             sync.Mutex
	sockets        []net.Conn
	copyActive     atomic.Bool
	rollbackWrites atomic.Int64
}

func (d *copySocketTracker) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	connection, err := d.Dialer.DialContext(ctx, network, address)
	if err == nil {
		connection = copyTrackedSocket{connection, d}
		d.mu.Lock()
		d.sockets = append(d.sockets, connection)
		d.mu.Unlock()
	}
	return connection, err
}

type copyTrackedSocket struct {
	net.Conn
	tracker *copySocketTracker
}

func (c copyTrackedSocket) Write(message []byte) (int, error) {
	// The fixture uses plaintext PostgreSQL; ordinary ROLLBACK is forbidden during COPY.
	if c.tracker.copyActive.Load() && len(message) > 5 && message[0] == 'Q' && string(message[5:]) == "ROLLBACK\x00" {
		c.tracker.rollbackWrites.Add(1)
	}
	return c.Conn.Write(message)
}
func (d *copySocketTracker) Dial(network, address string) (net.Conn, error) {
	return d.DialContext(context.Background(), network, address)
}
func (d *copySocketTracker) DialTimeout(network, address string, timeout time.Duration) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return d.DialContext(ctx, network, address)
}
func (d *copySocketTracker) close() {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, connection := range d.sockets {
		_ = connection.Close()
	}
}

// A canceled retained-input upload must return, roll back and replace its pooled connection.
func TestLiveCOPYCancellationBeforeDriverWatcher(t *testing.T) {
	d := performanceDatabase(t)
	_, run, source := stagedInputFixture(t, d)
	connector, err := pq.NewConnector(os.Getenv("FFUUZZ_FIX_TEST_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	gate := &copyCancellationGate{watcherDone: make(chan struct{}), rollbackEntered: make(chan struct{})}
	sockets := &copySocketTracker{}
	connector.Dialer(sockets)
	pool := sql.OpenDB(copyGatedConnector{connector, gate})
	pool.SetMaxOpenConns(1)
	pool.SetMaxIdleConns(1)
	wrapped := sqlx.NewDb(pool, "postgres")
	store := NewCampaignStore(wrapped, zerolog.Nop())
	t.Cleanup(func() { sockets.close(); gate.release(); _ = pool.Close() })

	var originalPID, replacementPID int
	if err := wrapped.Get(&originalPID, `SELECT pg_backend_pid()`); err != nil {
		t.Fatal(err)
	}
	var before, after struct{ Bytes, Rows int64 }
	if err := d.DB.QueryRow(`SELECT used_bytes,used_rows FROM storage_budget WHERE id`).Scan(&before.Bytes, &before.Rows); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	entered, done := make(chan struct{}), make(chan error, 1)
	go func() {
		done <- store.SaveRunInputs(ctx, run.ID, source.Digest(), nil, func(consume func(model.RecordingSession) error) error {
			if err := consume(source.Sessions[0]); err != nil {
				return err
			}
			close(entered)
			<-ctx.Done()
			<-gate.rollbackEntered
			return ctx.Err()
		})
	}()
	select {
	case <-entered:
	case err := <-done:
		t.Fatal("COPY did not reach its canceled input boundary", err)
	case <-time.After(3 * time.Second):
		t.Fatal("COPY preparation did not start")
	}
	sockets.copyActive.Store(true)
	cancel()
	select {
	case <-gate.rollbackEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("database/sql did not observe cancellation")
	}
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal("canceled COPY lost its caller's cancellation", err)
		}
	case <-time.After(2 * time.Second):
		// Unblock an unfixed driver so the assertion fails without hanging the suite.
		sockets.close()
		gate.release()
		err := <-done
		t.Fatal("COPY rollback waited for the delayed driver watcher", err)
	}
	sockets.copyActive.Store(false)
	gate.release()
	if sockets.rollbackWrites.Load() != 0 {
		t.Fatal("ordinary ROLLBACK was sent while COPY owned the protocol")
	}
	assertNoStagedPublication(t, d, run.ID)
	if err := d.DB.QueryRow(`SELECT used_bytes,used_rows FROM storage_budget WHERE id`).Scan(&after.Bytes, &after.Rows); err != nil || before != after {
		t.Fatal("canceled COPY changed retained quota", before, after, err)
	}

	// The same size-one pool must admit a fresh connection and preserve exact retry bytes.
	if err := wrapped.Get(&replacementPID, `SELECT pg_backend_pid()`); err != nil || originalPID == replacementPID {
		t.Fatal("the unfinished COPY connection was reused", originalPID, replacementPID, err)
	}
	if err := store.SaveRunInputs(context.Background(), run.ID, source.Digest(), nil, visitInputFixture(source)); err != nil {
		t.Fatal("fresh upload after cancellation failed", err)
	}
	if err := store.CompleteRun(context.Background(), run.ID, model.CampaignFinished, model.ExecutionStats{}, "TEST_COMPLETE"); err != nil {
		t.Fatal(err)
	}
	var restored []model.RecordingSession
	_, err = store.ReadRunInputs(context.Background(), run.CampaignID, run.ID, model.DefaultStorageLimits(), func(session model.RecordingSession) error {
		restored = append(restored, session)
		return nil
	})
	if err != nil || !reflect.DeepEqual(restored, source.Sessions) {
		t.Fatal("retry changed saved corpus bytes or order", err)
	}
}

// Explicit rollback also discards an unfinished COPY, while ordinary SQL keeps its connection.
func TestLiveCOPYExplicitRollbackAndOrdinaryTransactions(t *testing.T) {
	d := performanceDatabase(t)
	connection, err := d.DB.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = connection.Close() }()
	if _, err := connection.ExecContext(context.Background(), `CREATE TEMP TABLE copy_rollback_fixture(id INTEGER PRIMARY KEY,payload TEXT)`); err != nil {
		t.Fatal(err)
	}
	for _, commit := range []bool{false, true} {
		tx, err := connection.BeginTx(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(`INSERT INTO copy_rollback_fixture VALUES(1,'ordinary')`); err != nil {
			t.Fatal(err)
		}
		if commit {
			err = tx.Commit()
		} else {
			err = tx.Rollback()
		}
		var count int
		if err != nil {
			t.Fatal("ordinary transaction changed behavior", err)
		}
		if err := connection.QueryRowContext(context.Background(), `SELECT count(*) FROM copy_rollback_fixture`).Scan(&count); err != nil || count != map[bool]int{false: 0, true: 1}[commit] {
			t.Fatal("ordinary commit or rollback changed rows", count, err)
		}
	}
	tx, err := connection.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	stmt, err := tx.Prepare(`COPY copy_rollback_fixture(id,payload) FROM STDIN`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stmt.Close() }()
	if _, err := stmt.Exec(2, "uncommitted"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); !errors.Is(err, driver.ErrBadConn) {
		t.Fatal("unfinished COPY rollback did not discard its connection", err)
	}
	if err := connection.PingContext(context.Background()); !errors.Is(err, sql.ErrConnDone) {
		t.Fatal("discarded COPY connection remained available", err)
	}
}
