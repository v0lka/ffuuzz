package app

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

type browserShutdownTrace struct {
	mu    sync.Mutex
	steps []string
}

func (s *browserShutdownTrace) add(step string) {
	s.mu.Lock()
	s.steps = append(s.steps, step)
	s.mu.Unlock()
}

func (s *browserShutdownTrace) snapshot() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.steps...)
}

// Observer cancellation does not cancel this producer's owned cleanup.
type browserShutdownOwner struct {
	beginCalls   atomic.Int32
	cleanupCalls atomic.Int32
	joined       atomic.Bool
	started      chan struct{}
	release      chan struct{}
	done         chan struct{}
	once         sync.Once
	releaseOnce  sync.Once
	trace        *browserShutdownTrace
	err          error
}

func newBrowserShutdownOwner(trace *browserShutdownTrace) *browserShutdownOwner {
	return &browserShutdownOwner{started: make(chan struct{}), release: make(chan struct{}), done: make(chan struct{}), trace: trace}
}

func (s *browserShutdownOwner) BeginShutdown() { s.beginCalls.Add(1) }

func (s *browserShutdownOwner) releaseWriter() { s.releaseOnce.Do(func() { close(s.release) }) }

func (s *browserShutdownOwner) Close(ctx context.Context) error {
	if ctx.Done() == nil {
		s.joined.Store(true)
	}
	s.once.Do(func() {
		s.cleanupCalls.Add(1)
		close(s.started)
		go func() {
			<-s.release
			s.trace.add("browser")
			close(s.done)
		}()
	})
	select {
	case <-s.done:
		return s.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestRuntimeBrowserCaptureOutlivesObserversBeforeSQLAndPostgresClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		trace := &browserShutdownTrace{}
		owner := newBrowserShutdownOwner(trace)
		defer owner.releaseWriter()
		private := errors.New("PRIVATE_BROWSER_CAPTURE_FINALIZATION_CAUSE")
		owner.err = private
		var sqlCalls, pgCalls atomic.Int32
		c := testComponents()
		c.BrowserCapture = owner
		c.Database = testDatabase(func() error {
			sqlCalls.Add(1)
			select {
			case <-owner.done:
			default:
				t.Error("SQL closed while the browser writer was active")
			}
			trace.add("sql")
			return nil
		})
		c.DatabaseProcess = testCloser(func(ctx context.Context) error {
			pgCalls.Add(1)
			if ctx.Err() != nil || sqlCalls.Load() != 1 {
				t.Error("PostgreSQL close lost its fresh budget or preceded SQL")
			}
			trace.add("postgres")
			return nil
		})
		r, err := New(c, 50*time.Millisecond)
		if err != nil {
			t.Fatal(err)
		}
		observer, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
		defer cancel()
		if err := r.Close(observer); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("observer lost its own deadline", err)
		}
		synctest.Wait()
		// The shared drain budget also expires before the writer is released.
		time.Sleep(100 * time.Millisecond)
		synctest.Wait()
		if sqlCalls.Load() != 0 || pgCalls.Load() != 0 {
			t.Fatal("shared deadline released browser persistence dependencies")
		}
		if !owner.joined.Load() {
			t.Fatal("runtime did not join browser-owned cleanup independently of its deadline")
		}
		canceled, stop := context.WithCancel(context.Background())
		stop()
		if err := r.Close(canceled); !errors.Is(err, context.Canceled) {
			t.Fatal("second observer did not retain cancellation", err)
		}
		if owner.beginCalls.Load() != 1 || owner.cleanupCalls.Load() != 1 {
			t.Fatal("observers duplicated admission closure or cleanup", owner.beginCalls.Load(), owner.cleanupCalls.Load())
		}
		owner.releaseWriter()
		for range 3 {
			err := r.Close(context.Background())
			if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, private) || strings.Contains(err.Error(), private.Error()) {
				t.Fatal("owned cleanup lost or disclosed its final error", err)
			}
		}
		if sqlCalls.Load() != 1 || pgCalls.Load() != 1 || owner.beginCalls.Load() != 1 || owner.cleanupCalls.Load() != 1 {
			t.Fatal("resources were cleaned more than once")
		}
		if got := trace.snapshot(); !reflect.DeepEqual(got, []string{"browser", "sql", "postgres"}) {
			t.Fatal("browser persistence shutdown order changed", got)
		}
	})
}

func TestRuntimeBrowserCaptureAdmissionClosesBeforeCancellationAndDraining(t *testing.T) {
	c := testComponents()
	var began atomic.Bool
	var beginCalls, cleanupCalls atomic.Int32
	execution, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.BrowserCapture = testOperations{
		begin: func() {
			beginCalls.Add(1)
			if execution.Err() != nil {
				t.Error("browser admission closed after execution cancellation")
			}
			began.Store(true)
		},
		close: func(context.Context) error {
			cleanupCalls.Add(1)
			if !began.Load() {
				t.Error("browser drain preceded admission closure")
			}
			return nil
		},
	}
	c.Capture = testCloser(func(context.Context) error {
		if !began.Load() || execution.Err() == nil {
			t.Error("capture draining preceded browser admission closure/cancellation")
		}
		return nil
	})
	r, err := New(c, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	r.cancel = cancel
	if err := r.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if beginCalls.Load() != 1 || cleanupCalls.Load() < 1 {
		t.Fatal("browser lifecycle was omitted", beginCalls.Load(), cleanupCalls.Load())
	}
}

func TestPartialCleanupJoinsBrowserCaptureAfterExpiredBudget(t *testing.T) {
	for _, dependencies := range []string{"browser_only", "sql", "postgres", "sql_and_postgres"} {
		for _, expired := range []bool{false, true} {
			t.Run(dependencies+map[bool]string{false: "/drain_expires", true: "/already_expired"}[expired], func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					trace := &browserShutdownTrace{}
					owner := newBrowserShutdownOwner(trace)
					defer owner.releaseWriter()
					var sqlCalls, pgCalls atomic.Int32
					c := Components{BrowserCapture: owner}
					if dependencies == "sql" || dependencies == "sql_and_postgres" {
						c.Database = testDatabase(func() error {
							sqlCalls.Add(1)
							select {
							case <-owner.done:
							default:
								t.Error("partial startup closed SQL before browser cleanup")
							}
							trace.add("sql")
							return nil
						})
					}
					if dependencies == "postgres" || dependencies == "sql_and_postgres" {
						c.DatabaseProcess = testCloser(func(ctx context.Context) error {
							pgCalls.Add(1)
							select {
							case <-owner.done:
							default:
								t.Error("partial startup stopped PostgreSQL before browser cleanup")
							}
							if ctx.Err() != nil {
								t.Error("PostgreSQL inherited an expired partial-cleanup budget")
							}
							trace.add("postgres")
							return nil
						})
					}
					ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
					defer cancel()
					if expired {
						time.Sleep(20 * time.Millisecond)
					}
					result := make(chan error, 1)
					go func() { result <- Cleanup(ctx, c) }()
					<-owner.started
					time.Sleep(20 * time.Millisecond)
					synctest.Wait()
					if sqlCalls.Load() != 0 || pgCalls.Load() != 0 {
						t.Fatal("partial cleanup expired before its producer joined")
					}
					if !owner.joined.Load() {
						t.Fatal("partial cleanup did not join the browser owner after deadline expiry")
					}
					select {
					case err := <-result:
						t.Fatal("partial cleanup returned before browser persistence finished", err)
					default:
					}
					owner.releaseWriter()
					if err := <-result; !errors.Is(err, context.DeadlineExceeded) {
						t.Fatal("partial cleanup lost its deadline", err)
					}
					// External SQL close may finish after the expired observer returns.
					synctest.Wait()
					if owner.beginCalls.Load() != 1 || owner.cleanupCalls.Load() != 1 {
						t.Fatal("partial cleanup duplicated browser ownership")
					}
					want := []string{"browser"}
					if c.Database != nil {
						want = append(want, "sql")
					}
					if c.DatabaseProcess != nil {
						want = append(want, "postgres")
					}
					if got := trace.snapshot(); !reflect.DeepEqual(got, want) {
						t.Fatal("partial startup cleanup order changed", got, want)
					}
				})
			})
		}
	}
}
