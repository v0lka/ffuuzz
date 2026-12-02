package app

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

type shutdownProgressLog struct {
	mu     sync.Mutex
	events []ShutdownProgress
}

func (l *shutdownProgressLog) observe(event ShutdownProgress) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, event)
}

func (l *shutdownProgressLog) snapshot() []ShutdownProgress {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]ShutdownProgress(nil), l.events...)
}

// Diagnostics describe mandatory joins without changing their owner or wait bounds.
func TestShutdownProgressTracksExtendedBrowserAndSQLJoins(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		trace := &browserShutdownTrace{}
		browser := newBrowserShutdownOwner(trace)
		defer browser.releaseWriter()
		log := &shutdownProgressLog{}
		c := testComponents()
		c.BrowserCapture, c.OnShutdownProgress = browser, log.observe
		sqlEntered, releaseSQL := make(chan struct{}), make(chan struct{})
		unblockSQL := sync.OnceFunc(func() { close(releaseSQL) })
		defer unblockSQL()
		var sqlCalls, pgCalls atomic.Int32
		c.Database = testDatabase(func() error {
			sqlCalls.Add(1)
			select {
			case <-browser.done:
			default:
				t.Error("SQL preceded the browser writer join")
			}
			close(sqlEntered)
			<-releaseSQL
			return nil
		})
		c.DatabaseProcess = testCloser(func(ctx context.Context) error {
			pgCalls.Add(1)
			deadline, ok := ctx.Deadline()
			if !ok || time.Until(deadline) != databaseProcessShutdownTimeout || ctx.Err() != nil {
				t.Error("progress reporting changed the fresh PostgreSQL budget")
			}
			return nil
		})
		r, err := New(c, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		observer, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
		defer cancel()
		if err = r.Close(observer); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("observer deadline changed", err)
		}
		time.Sleep(2 * time.Second)
		synctest.Wait()
		events := log.snapshot()
		if len(events) == 0 || events[0].Phase != "components" || events[0].Extended {
			t.Fatal("missing initial drain observation", events)
		}
		last := events[len(events)-1]
		if last.Phase != "browser_capture" || !last.Extended || last.Elapsed < time.Second {
			t.Fatal("required browser join is not visible after the shared deadline", events)
		}
		if sqlCalls.Load() != 0 || pgCalls.Load() != 0 {
			t.Fatal("diagnostics abandoned the browser join")
		}
		browser.releaseWriter()
		synctest.Wait()
		select {
		case <-sqlEntered:
		default:
			t.Fatal("SQL close did not start after the browser join")
		}
		events = log.snapshot()
		last = events[len(events)-1]
		if last.Phase != "database" || !last.Extended || pgCalls.Load() != 0 {
			t.Fatal("pending SQL is not distinguished from PostgreSQL stop", events)
		}
		unblockSQL()
		if err = r.Close(context.Background()); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("shared timeout result changed", err)
		}
		events = log.snapshot()
		var phases []string
		var elapsed time.Duration
		for _, event := range events {
			if event.Elapsed < elapsed {
				t.Fatal("shutdown elapsed time moved backwards", events)
			}
			elapsed = event.Elapsed
			if len(phases) == 0 || phases[len(phases)-1] != event.Phase {
				phases = append(phases, event.Phase)
			}
		}
		if !reflect.DeepEqual(phases, []string{"components", "browser_capture", "database", "database_process", "complete"}) {
			t.Fatal("shutdown phase ordering changed", phases)
		}
		for range 3 {
			_ = r.Close(context.Background())
		}
		if !reflect.DeepEqual(events, log.snapshot()) || sqlCalls.Load() != 1 || pgCalls.Load() != 1 || browser.cleanupCalls.Load() != 1 {
			t.Fatal("later observers repeated diagnostics or cleanup")
		}
	})
}

func TestShutdownProgressFinishesBeforeLateDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		log := &shutdownProgressLog{}
		c := testComponents()
		c.OnShutdownProgress = log.observe
		r, err := New(c, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if err = r.Close(context.Background()); err != nil {
			t.Fatal(err)
		}
		events := log.snapshot()
		if len(events) != 3 || events[0].Phase != "components" || events[1].Phase != "database" || events[2].Phase != "complete" {
			t.Fatal("unexpected normal shutdown observations", events)
		}
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if !reflect.DeepEqual(events, log.snapshot()) {
			t.Fatal("a finished shutdown reported a later extended drain", log.snapshot())
		}
		for _, event := range events {
			if event.Extended {
				t.Fatal("normal shutdown marked as extended", events)
			}
		}
	})
}

func TestShutdownProgressObservesDeadlineDuringOwnedSQLJoin(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		log := &shutdownProgressLog{}
		c := testComponents()
		c.OnShutdownProgress = log.observe
		release := make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		defer unblock()
		c.Database = testDatabase(func() error { <-release; return nil })
		var pgCalls atomic.Int32
		c.DatabaseProcess = testCloser(func(context.Context) error { pgCalls.Add(1); return nil })
		r, err := New(c, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		observer, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
		defer cancel()
		if err = r.Close(observer); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Second)
		synctest.Wait()
		events := log.snapshot()
		if len(events) != 3 || events[1].Phase != "database" || events[1].Extended || events[2].Phase != "database" || !events[2].Extended || events[2].Elapsed < time.Second {
			t.Fatal("a blocked SQL close hid the expired drain budget", events)
		}
		if pgCalls.Load() != 0 {
			t.Fatal("diagnostics stopped PostgreSQL before SQL returned")
		}
		unblock()
		if err = r.Close(context.Background()); !errors.Is(err, context.DeadlineExceeded) || pgCalls.Load() != 1 {
			t.Fatal("diagnostics changed cleanup ownership or its result", err)
		}
	})
}

func TestShutdownProgressObserverPanicCannotInterruptCleanup(t *testing.T) {
	c := testComponents()
	private := errors.New("PRIVATE_DATABASE_CLOSE_CAUSE")
	var sqlCalls, pgCalls atomic.Int32
	c.Database = testDatabase(func() error { sqlCalls.Add(1); return private })
	c.DatabaseProcess = testCloser(func(context.Context) error { pgCalls.Add(1); return nil })
	var phases []string
	c.OnShutdownProgress = func(event ShutdownProgress) {
		phases = append(phases, event.Phase)
		panic("PRIVATE_DIAGNOSTIC_OBSERVER_CAUSE")
	}
	r, err := New(c, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if err = r.Close(context.Background()); !errors.Is(err, private) {
		t.Fatal("observer replaced the cleanup result", err)
	}
	if !reflect.DeepEqual(phases, []string{"components", "database", "database_process", "complete"}) || sqlCalls.Load() != 1 || pgCalls.Load() != 1 {
		t.Fatal("observer panic interrupted cleanup", phases)
	}
}
