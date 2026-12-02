// Package app owns the lifetime of components assembled by the CLI.
package app

import (
	"context"
	"errors"
	"io"
	"net/http"
	"sync"
	"time"
)

// Interfaces describe lifecycle responsibilities, not concrete infrastructure.
type Server interface {
	ListenAndServe() error
	Shutdown(context.Context) error
}

type Operations interface {
	BeginShutdown()
	Close(context.Context) error
}

type Engine interface {
	StartReproduceWorker(context.Context)
	StopAll(context.Context) error
}

type Closer interface {
	Close(context.Context) error
}

// A database drainer closes its signal when final writes finish or their own budget expires.
type databaseDrainer interface {
	DatabaseDrainDone() <-chan struct{}
}

const databaseProcessShutdownTimeout = 30 * time.Second

// Components transfers ownership of ready components to one Runtime.
// Protocol replaces network listeners for an MCP stdio session.
type Components struct {
	API             Server
	Proxy           Server
	Operations      Operations
	Autopilot       Operations // Optional task, Planner and child worker lifecycle owner.
	LocalModel      Operations // Optional owned inference process and asset preparation.
	BrowserCapture  Operations // Optional owned manual browser, proxy and accepted writers.
	Engine          Engine
	Traffic         Closer
	GRPC            Closer
	Capture         Closer
	Crawler         Closer
	Resolver        Closer
	Database        io.Closer
	DatabaseProcess Closer                      // Optional owned PostgreSQL process, stopped after SQL closes.
	Ownership       func(context.Context) error // Bounds its own I/O; ctx cancels the observer.
	Protocol        func(context.Context) error
	Refresh         func(context.Context)
	Group           func(context.Context)
	// Optional diagnostics must return promptly; they cannot change cleanup results.
	OnShutdownProgress func(ShutdownProgress)
}

// Runtime separates startup wiring from serving, cancellation and resource release.
type Runtime struct {
	components Components
	timeout    time.Duration
	mu         sync.Mutex
	started    bool
	closing    bool
	cancel     context.CancelFunc
	workers    sync.WaitGroup
	closeOnce  sync.Once
	done       chan struct{}
	closeErr   error
}

// New validates the complete application before any listener can start.
func New(components Components, timeout time.Duration) (*Runtime, error) {
	if timeout <= 0 || components.Operations == nil || components.Engine == nil || components.Database == nil ||
		components.Ownership == nil || components.Traffic == nil || components.GRPC == nil || components.Capture == nil || components.Crawler == nil || components.Resolver == nil {
		return nil, errors.New("application lifecycle dependencies are incomplete")
	}
	if components.Protocol == nil && (components.API == nil || components.Proxy == nil) {
		return nil, errors.New("application listeners are incomplete")
	}
	return newRuntime(components, timeout), nil
}

func newRuntime(components Components, timeout time.Duration) *Runtime {
	return &Runtime{components: components, timeout: timeout, done: make(chan struct{})}
}

// Cleanup releases a partially constructed application without starting it.
func Cleanup(ctx context.Context, components Components) error {
	// Partial startup has one owner and uses the explicitly supplied cleanup budget.
	r := newRuntime(components, 0)
	if components.Operations != nil {
		components.Operations.BeginShutdown()
	}
	if components.Autopilot != nil {
		components.Autopilot.BeginShutdown()
	}
	if components.LocalModel != nil {
		components.LocalModel.BeginShutdown()
	}
	if components.BrowserCapture != nil {
		components.BrowserCapture.BeginShutdown()
	}
	return r.shutdown(ctx)
}

// Run serves once. Parent cancellation is a normal request to shut down.
func (r *Runtime) Run(parent context.Context) error {
	r.mu.Lock()
	if r.started || r.closing {
		r.mu.Unlock()
		return errors.New("application runtime cannot be started again")
	}
	r.started = true
	ctx, cancel := context.WithCancel(parent)
	r.cancel = cancel
	// Reserve before unlocking so Close cannot race Wait against a later Add.
	r.workers.Add(1)
	r.mu.Unlock()

	// Validate ownership before starting any producer or listener.
	ownerErr := r.components.Ownership(ctx)
	if ownerErr != nil {
		r.workers.Done()
		cancel()
		return errors.Join(&componentError{"database ownership", "startup", ownerErr}, r.Close(context.Background()))
	}
	exited := make(chan error, 3)
	run := func(name string, serve func(context.Context) error) {
		err := serve(ctx)
		if ctx.Err() != nil || errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		if err != nil {
			err = &componentError{name, "serve", err}
		}
		exited <- err
	}
	go func() {
		defer r.workers.Done()
		var workers sync.WaitGroup
		start := func(fn func()) {
			workers.Add(1)
			go func() { defer workers.Done(); fn() }()
		}
		// Ownership loss cancels admission and execution through the same shutdown path.
		start(func() {
			ticker := time.NewTicker(time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					err := r.components.Ownership(ctx)
					if err != nil {
						if ctx.Err() == nil {
							exited <- &componentError{"database ownership", "monitor", err}
						}
						return
					}
				}
			}
		})
		// No producer starts after this supervisor has finished launching work.
		if ctx.Err() == nil {
			r.components.Engine.StartReproduceWorker(ctx)
			if r.components.Protocol != nil {
				start(func() { run("MCP", r.components.Protocol) })
			} else {
				start(func() { run("API", func(context.Context) error { return r.components.API.ListenAndServe() }) })
				start(func() { run("proxy", func(context.Context) error { return r.components.Proxy.ListenAndServe() }) })
			}
			if r.components.Refresh != nil {
				start(func() { r.components.Refresh(ctx) })
			}
			if r.components.Group != nil {
				start(func() { r.components.Group(ctx) })
			}
		}
		workers.Wait()
	}()

	var runErr error
	select {
	case <-ctx.Done():
	case runErr = <-exited:
	}
	cancel()
	// Run waits for owned cleanup; required browser/SQL joins can outlive the drain budget.
	return errors.Join(runErr, r.Close(context.Background()))
}

// Close closes admission before waiting on HTTP, storage or campaign completion.
// Concurrent callers share one cleanup; each caller retains its own wait bound.
func (r *Runtime) Close(ctx context.Context) error {
	r.closeOnce.Do(func() {
		r.mu.Lock()
		r.closing = true
		if r.components.BrowserCapture != nil {
			r.components.BrowserCapture.BeginShutdown()
		}
		if r.cancel != nil {
			r.cancel()
		}
		r.mu.Unlock()
		if r.components.Operations != nil {
			r.components.Operations.BeginShutdown()
		}
		if r.components.Autopilot != nil {
			r.components.Autopilot.BeginShutdown()
		}
		if r.components.LocalModel != nil {
			r.components.LocalModel.BeginShutdown()
		}
		go func() {
			// The runtime owns cleanup; callers only bound their own wait.
			shutdown, cancel := context.WithTimeout(context.Background(), r.timeout)
			defer cancel()
			r.closeErr = r.shutdown(shutdown)
			close(r.done)
		}()
	})
	select {
	case <-r.done:
		return r.closeErr
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *Runtime) shutdown(ctx context.Context) error {
	c := r.components
	progress, finishProgress := observeShutdownProgress(ctx, c.OnShutdownProgress)
	defer finishProgress()
	progress("components")
	results := make(chan error, 16)
	pending := 0
	stop := func(name string, close func(context.Context) error) {
		pending++
		go func() {
			err := close(ctx)
			if err != nil {
				err = &componentError{name, "shutdown", err}
			}
			results <- err
		}()
	}
	// Cancellation and draining proceed together, leaving every component time
	// to persist terminal state rather than consuming the budget in sequence.
	if c.BrowserCapture != nil {
		stop("browser capture", c.BrowserCapture.Close)
	}
	if c.API != nil {
		stop("API", c.API.Shutdown)
	}
	if c.Proxy != nil {
		stop("proxy", func(ctx context.Context) error {
			err := c.Proxy.Shutdown(ctx)
			// No producer can enqueue after the proxy drain has acknowledged completion.
			if c.Capture != nil {
				err = errors.Join(err, c.Capture.Close(ctx))
			}
			return err
		})
	} else if c.Capture != nil {
		stop("capture", c.Capture.Close)
	}
	if c.Operations != nil {
		stop("operations", c.Operations.Close)
	}
	if c.Autopilot != nil {
		stop("autopilot", c.Autopilot.Close)
	}
	if c.LocalModel != nil {
		stop("local model", c.LocalModel.Close)
	}
	var engineDone <-chan struct{}
	engineDrain := ctx
	if c.Engine != nil {
		if writer, ok := c.Engine.(interface{ ShutdownWriteBudget() time.Duration }); ok && c.Database != nil {
			minimum := time.Now().Add(writer.ShutdownWriteBudget())
			if deadline, limited := ctx.Deadline(); limited && deadline.Before(minimum) {
				var cancel context.CancelFunc
				engineDrain, cancel = context.WithDeadline(context.WithoutCancel(ctx), minimum)
				defer cancel()
			}
		}
		done := make(chan struct{})
		engineDone = done
		stop("engine", func(context.Context) error {
			defer close(done)
			return c.Engine.StopAll(engineDrain)
		})
	}
	for _, service := range []struct {
		name   string
		closer Closer
	}{{"traffic", c.Traffic}, {"gRPC", c.GRPC}, {"crawler", c.Crawler}, {"resolver", c.Resolver}} {
		if service.closer != nil {
			stop(service.name, service.closer.Close)
		}
	}
	stop("background workers", func(ctx context.Context) error {
		done := make(chan struct{})
		go func() { r.workers.Wait(); close(done) }()
		select {
		case <-done:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	var failures []error
	for pending > 0 {
		select {
		case err := <-results:
			if err != nil {
				failures = append(failures, err)
			}
			pending--
		case <-ctx.Done():
			failures = append(failures, ctx.Err())
			pending = 0
		}
	}
	// Manual capture owns its producer and writer join independently of the shared deadline.
	if c.BrowserCapture != nil {
		progress("browser_capture")
		if err := c.BrowserCapture.Close(context.Background()); err != nil {
			failures = append(failures, &componentError{"browser capture", "shutdown", err})
		}
	}
	if c.Database != nil {
		// These owners have already started closing concurrently. Keep SQL open
		// until each existing final-write window ends, even if the shared wait timed out.
		for _, owner := range []any{c.Operations, c.Autopilot, c.GRPC, c.Crawler} {
			if drainer, ok := owner.(databaseDrainer); ok {
				<-drainer.DatabaseDrainDone()
			}
		}
		if engineDone != nil {
			// Engine's StopAll includes its pending completion queue after workers exit.
			select {
			case <-engineDone:
			case <-engineDrain.Done():
			}
		}
		progress("database")
		done := make(chan error, 1)
		go func() { done <- c.Database.Close() }()
		var err error
		select {
		case err = <-done:
		case <-ctx.Done():
			failures = append(failures, ctx.Err())
			if c.DatabaseProcess != nil {
				// The owned process must outlive every SQL pool.
				err = <-done
			}
		}
		if err != nil {
			failures = append(failures, &componentError{"database", "shutdown", err})
		}
	}
	if c.DatabaseProcess != nil {
		progress("database_process")
		// Process shutdown gets a fresh budget after SQL release.
		stop, cancel := context.WithTimeout(context.Background(), databaseProcessShutdownTimeout)
		err := c.DatabaseProcess.Close(stop)
		err = errors.Join(err, stop.Err())
		cancel()
		if err != nil {
			failures = append(failures, &componentError{"database process", "shutdown", err})
		}
	}
	return errors.Join(failures...)
}

// Public diagnostics identify the stage while errors.Is retains private causes.
type componentError struct {
	component string
	stage     string
	cause     error
}

func (e *componentError) Error() string { return e.component + " " + e.stage + " failed" }
func (e *componentError) Unwrap() error { return e.cause }
