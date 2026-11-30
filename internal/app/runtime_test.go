package app

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Fakes exercise ordering and ownership without opening ports or a database.
type testServer struct {
	serve func() error
	stop  func(context.Context) error
}

func (s testServer) ListenAndServe() error              { return s.serve() }
func (s testServer) Shutdown(ctx context.Context) error { return s.stop(ctx) }

type testOperations struct {
	begin func()
	close func(context.Context) error
}

func (o testOperations) BeginShutdown()                  { o.begin() }
func (o testOperations) Close(ctx context.Context) error { return o.close(ctx) }

type testEngine struct {
	start func(context.Context)
	stop  func(context.Context) error
}

func (e testEngine) StartReproduceWorker(ctx context.Context) { e.start(ctx) }
func (e testEngine) StopAll(ctx context.Context) error        { return e.stop(ctx) }

type testCloser func(context.Context) error

func (c testCloser) Close(ctx context.Context) error { return c(ctx) }

type testDatabase func() error

func (d testDatabase) Close() error { return d() }

func testComponents() Components {
	server := func() Server {
		done := make(chan struct{})
		stop := sync.OnceFunc(func() { close(done) })
		return testServer{
			serve: func() error { <-done; return nil },
			stop:  func(context.Context) error { stop(); return nil },
		}
	}
	close := testCloser(func(context.Context) error { return nil })
	return Components{
		API: server(), Proxy: server(), Ownership: func(context.Context) error { return nil },
		Operations: testOperations{begin: func() {}, close: close},
		Engine:     testEngine{start: func(context.Context) {}, stop: close},
		Traffic:    close, GRPC: close, Capture: close, Crawler: close, Resolver: close, Database: testDatabase(func() error { return nil }),
	}
}

func requireSignal(t *testing.T, signal <-chan struct{}) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(3 * time.Second):
		t.Fatal("lifecycle step did not complete")
	}
}

func TestRuntimeRejectsIncompleteDependenciesBeforeServing(t *testing.T) {
	for name, remove := range map[string]func(*Components){
		"traffic":   func(c *Components) { c.Traffic = nil },
		"capture":   func(c *Components) { c.Capture = nil },
		"ownership": func(c *Components) { c.Ownership = nil },
		"API":       func(c *Components) { c.API = nil }, "proxy": func(c *Components) { c.Proxy = nil },
		"operations": func(c *Components) { c.Operations = nil }, "engine": func(c *Components) { c.Engine = nil },
		"gRPC": func(c *Components) { c.GRPC = nil }, "crawler": func(c *Components) { c.Crawler = nil },
		"resolver": func(c *Components) { c.Resolver = nil }, "database": func(c *Components) { c.Database = nil },
	} {
		t.Run(name, func(t *testing.T) {
			c := testComponents()
			remove(&c)
			if _, err := New(c, time.Second); err == nil {
				t.Fatal("incomplete application accepted")
			}
		})
	}
	if _, err := New(testComponents(), 0); err == nil {
		t.Fatal("unbounded shutdown accepted")
	}
}

func TestRuntimeCancelsWorkBeforeHTTPDrainsAndClosesDatabaseLast(t *testing.T) {
	c := testComponents()
	started := make(chan struct{})
	listenerDone := make(chan struct{})
	admissionClosed := make(chan struct{})
	operationsDone := make(chan struct{})
	engineDone := make(chan struct{})
	maintenanceDone := make(chan struct{})
	var execution context.Context
	var apiDrained atomic.Bool
	c.Engine = testEngine{
		start: func(ctx context.Context) { execution = ctx },
		stop: func(ctx context.Context) error {
			if ctx.Err() != nil {
				return errors.New("engine lost its persistence window")
			}
			close(engineDone)
			return nil
		},
	}
	c.Operations = testOperations{
		begin: func() { close(admissionClosed) },
		close: func(ctx context.Context) error {
			if ctx.Err() != nil {
				return errors.New("operations lost their persistence window")
			}
			close(operationsDone)
			return nil
		},
	}
	c.Group = func(ctx context.Context) { <-ctx.Done(); close(maintenanceDone) }
	c.API = testServer{
		serve: func() error { close(started); <-listenerDone; return nil },
		stop: func(ctx context.Context) error {
			// HTTP cannot finish until the work it serves has been canceled.
			select {
			case <-admissionClosed:
			default:
				return errors.New("HTTP drain preceded admission closure")
			}
			if execution.Err() == nil {
				return errors.New("HTTP drain preceded execution cancellation")
			}
			for _, done := range []<-chan struct{}{operationsDone, engineDone} {
				select {
				case <-done:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			apiDrained.Store(true)
			close(listenerDone)
			return nil
		},
	}
	var databaseClosed atomic.Bool
	c.Database = testDatabase(func() error {
		if !apiDrained.Load() {
			return errors.New("database closed before HTTP drained")
		}
		select {
		case <-maintenanceDone:
		default:
			return errors.New("database closed before maintenance stopped")
		}
		databaseClosed.Store(true)
		return nil
	})
	runtime, err := New(c, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- runtime.Run(ctx) }()
	requireSignal(t, started)
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("shutdown deadlocked while HTTP awaited execution cancellation")
	}
	if !databaseClosed.Load() {
		t.Fatal("database ownership was not released")
	}
}

func TestRuntimeProtocolEOFStopsWithoutStartingNetworkListeners(t *testing.T) {
	c := testComponents()
	var listeners atomic.Int32
	c.API = testServer{serve: func() error { listeners.Add(1); return nil }, stop: func(context.Context) error { return nil }}
	c.Proxy = c.API
	c.Protocol = func(context.Context) error { return nil }
	runtime, err := New(c, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if err := runtime.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if listeners.Load() != 0 {
		t.Fatal("stdio started an HTTP listener")
	}
}

func TestRuntimeListenerFailureStopsPeersAndKeepsDiagnosticsPrivate(t *testing.T) {
	c := testComponents()
	cause := errors.New("PRIVATE_RUNTIME_ERROR_CANARY")
	c.API = testServer{serve: func() error { return cause }, stop: func(context.Context) error { return nil }}
	var closed atomic.Bool
	c.Database = testDatabase(func() error { closed.Store(true); return nil })
	runtime, err := New(c, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	err = runtime.Run(context.Background())
	if !errors.Is(err, cause) || strings.Contains(err.Error(), cause.Error()) {
		t.Fatalf("private cause was lost or exposed: %v", err)
	}
	if !closed.Load() {
		t.Fatal("listener failure retained database ownership")
	}
}

func TestRuntimeConcurrentCloseOwnsResourcesExactlyOnce(t *testing.T) {
	c := testComponents()
	var admission, operations, database atomic.Int32
	c.Operations = testOperations{
		begin: func() { admission.Add(1) },
		close: func(context.Context) error { operations.Add(1); return nil },
	}
	c.Database = testDatabase(func() error { database.Add(1); return nil })
	runtime, err := New(c, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	var callers sync.WaitGroup
	for i := 0; i < 20; i++ {
		callers.Add(1)
		go func() {
			defer callers.Done()
			if err := runtime.Close(context.Background()); err != nil {
				t.Error(err)
			}
		}()
	}
	callers.Wait()
	if admission.Load() != 1 || operations.Load() != 1 || database.Load() != 1 {
		t.Fatal("resources were closed more than once")
	}
	if err := runtime.Run(context.Background()); err == nil {
		t.Fatal("closed runtime restarted")
	}
}

// Shutdown must join a startup already in progress before releasing its stores.
func TestRuntimeCloseDuringStartupWaitsForSupervisor(t *testing.T) {
	c := testComponents()
	entered, release, admission := make(chan struct{}), make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	c.Engine = testEngine{
		start: func(context.Context) { close(entered); <-release },
		stop:  func(context.Context) error { return nil },
	}
	c.Operations = testOperations{begin: func() { close(admission) }, close: func(context.Context) error { return nil }}
	var databaseClosed atomic.Bool
	c.Database = testDatabase(func() error { databaseClosed.Store(true); return nil })
	runtime, err := New(c, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	runDone, closeDone := make(chan error, 1), make(chan error, 1)
	go func() { runDone <- runtime.Run(context.Background()) }()
	requireSignal(t, entered)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	go func() { closeDone <- runtime.Close(ctx) }()
	requireSignal(t, admission)
	if databaseClosed.Load() {
		t.Fatal("database closed while startup still owned work")
	}
	unblock()
	for _, done := range []<-chan error{runDone, closeDone} {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("startup and shutdown did not converge")
		}
	}
	if !databaseClosed.Load() {
		t.Fatal("database ownership was not released")
	}
}

func TestStartupCleanupReleasesPartialResourcesAndPreservesSafeErrors(t *testing.T) {
	var resolverClosed, databaseClosed atomic.Bool
	cause := errors.New("PRIVATE_STARTUP_PATH_CANARY")
	err := Cleanup(context.Background(), Components{
		Resolver: testCloser(func(context.Context) error { resolverClosed.Store(true); return cause }),
		Database: testDatabase(func() error {
			if !resolverClosed.Load() {
				return errors.New("database closed before partial resources")
			}
			databaseClosed.Store(true)
			return nil
		}),
	})
	if !errors.Is(err, cause) || strings.Contains(err.Error(), cause.Error()) {
		t.Fatalf("unsafe cleanup error: %v", err)
	}
	if !databaseClosed.Load() {
		t.Fatal("partial startup leaked database ownership")
	}
}

func TestRuntimeCloseBoundsUncooperativeShutdown(t *testing.T) {
	c := testComponents()
	release, finished := make(chan struct{}), make(chan struct{})
	c.API = testServer{serve: func() error { return nil }, stop: func(context.Context) error { <-release; close(finished); return nil }}
	runtime, err := New(c, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	err = runtime.Close(ctx)
	close(release)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("deadline lost: %v", err)
	}
	requireSignal(t, finished)
	requireSignal(t, runtime.done)
}

// Losing the owner session must stop admission, execution and listeners.
func TestRuntimeOwnershipLossStopsApplication(t *testing.T) {
	c := testComponents()
	cause := errors.New("PRIVATE_OWNER_SESSION_FAILURE")
	var probes atomic.Int32
	c.Ownership = func(context.Context) error {
		if probes.Add(1) > 1 {
			return cause
		}
		return nil
	}
	admission := make(chan struct{})
	c.Operations = testOperations{begin: func() { close(admission) }, close: func(context.Context) error { return nil }}
	runtime, err := New(c, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- runtime.Run(context.Background()) }()
	requireSignal(t, admission)
	if err := <-done; !errors.Is(err, cause) || strings.Contains(err.Error(), cause.Error()) {
		t.Fatalf("unsafe ownership shutdown: %v", err)
	}
}

// A failed initial probe cannot expose even a briefly usable listener.
func TestRuntimeOwnershipFailurePreventsStartup(t *testing.T) {
	c := testComponents()
	cause := errors.New("owner lost")
	c.Ownership = func(context.Context) error { return cause }
	var started atomic.Bool
	c.Engine = testEngine{start: func(context.Context) { started.Store(true) }, stop: func(context.Context) error { return nil }}
	c.API = testServer{serve: func() error { started.Store(true); return nil }, stop: func(context.Context) error { return nil }}
	runtime, err := New(c, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if err = runtime.Run(context.Background()); !errors.Is(err, cause) {
		t.Fatal(err)
	}
	if started.Load() {
		t.Fatal("work started without ownership")
	}
}

// The capture queue retains SQL until proxy producers and accepted writes drain.
func TestRuntimeDrainsCaptureAfterProxyBeforeDatabase(t *testing.T) {
	c := testComponents()
	proxyDone, captureDone := make(chan struct{}), make(chan struct{})
	c.Proxy = testServer{stop: func(context.Context) error { close(proxyDone); return nil }}
	c.Capture = testCloser(func(context.Context) error {
		select {
		case <-proxyDone:
		default:
			return errors.New("capture closed before proxy")
		}
		close(captureDone)
		return nil
	})
	c.Database = testDatabase(func() error {
		select {
		case <-captureDone:
			return nil
		default:
			return errors.New("database closed before capture")
		}
	})
	if err := Cleanup(context.Background(), c); err != nil {
		t.Fatal(err)
	}
}
