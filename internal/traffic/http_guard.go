package traffic

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
)

var ErrHTTPAdmissionChanged = errors.New("task traffic admission changed before transport dispatch")

// HTTPGuardError distinguishes a rejected or cancelled application-owned send
// from an observation about the target. Its cause remains available to errors.Is.
type HTTPGuardError struct {
	Err error
}

func (e *HTTPGuardError) Error() string { return "task HTTP guard: " + e.Err.Error() }
func (e *HTTPGuardError) Unwrap() error { return e.Err }

// WrapHTTPGuardError is used only at trusted HTTPGuard boundaries. Ordinary
// target transport failures and client timeouts must remain unmarked.
func WrapHTTPGuardError(err error) error {
	if err == nil {
		return nil
	}
	var guarded *HTTPGuardError
	if errors.As(err, &guarded) {
		return err
	}
	return &HTTPGuardError{Err: err}
}

// HTTPGuard is trusted application metadata, never reconstructed from request
// headers. A task shares Lane across every owned execution. Callbacks must be
// concurrent safe and must not retain or mutate the request.
type HTTPGuard struct {
	Context       context.Context
	Lane          *Controller
	Check         func(context.Context, *http.Request) error
	Admit         func(context.Context, *http.Request) (func(), error)
	CheckRedirect func(*http.Request, []*http.Request) error
}

type httpGuardKey struct{}

func WithHTTPGuard(ctx context.Context, guard *HTTPGuard) context.Context {
	return context.WithValue(ctx, httpGuardKey{}, guard)
}

func HTTPGuardFromContext(ctx context.Context) *HTTPGuard {
	guard, _ := ctx.Value(httpGuardKey{}).(*HTTPGuard)
	return guard
}

// CopyHTTPGuard preserves only server-owned execution metadata across detached
// runtime boundaries. Observing request cancellation is deliberately not copied.
func CopyHTTPGuard(dst, src context.Context) context.Context {
	if guard := HTTPGuardFromContext(src); guard != nil {
		return WithHTTPGuard(dst, guard)
	}
	return dst
}

// BindHTTPGuardContext joins trusted task cancellation without binding accepted
// work to the lifetime of the HTTP/MCP observer which submitted it.
func BindHTTPGuardContext(ctx context.Context) (context.Context, func()) {
	guard := HTTPGuardFromContext(ctx)
	if guard == nil || guard.Context == nil {
		return ctx, func() {}
	}
	bound, cancel := context.WithCancelCause(ctx)
	stop := context.AfterFunc(guard.Context, func() { cancel(WrapHTTPGuardError(context.Cause(guard.Context))) })
	if guard.Context.Err() != nil {
		cancel(WrapHTTPGuardError(context.Cause(guard.Context)))
	}
	return bound, func() { stop(); cancel(context.Canceled) }
}

type httpAdmissionKey struct{}

// HTTPAdmission detects a task limit change between joint queue admission and
// the application's durable reservation. A request with an obsolete lease must
// never enter the underlying transport.
type HTTPAdmission struct {
	lane       *Controller
	generation atomic.Uint64
	recorded   atomic.Bool
}

func NewHTTPAdmission(ctx context.Context) (context.Context, *HTTPAdmission) {
	marker := &HTTPAdmission{}
	if guard := HTTPGuardFromContext(ctx); guard != nil {
		marker.lane = guard.Lane
	}
	return context.WithValue(ctx, httpAdmissionKey{}, marker), marker
}

// Called with lane.mu held at the atomic pacing/concurrency commit.
func recordHTTPAdmission(ctx context.Context, lane *Controller) {
	if marker, ok := ctx.Value(httpAdmissionKey{}).(*HTTPAdmission); ok && marker.lane == lane {
		marker.generation.Store(lane.generation)
		marker.recorded.Store(true)
	}
}

func (a *HTTPAdmission) Recorded() bool { return a.lane == nil || a.recorded.Load() }

func (a *HTTPAdmission) Valid() bool {
	if a.lane == nil {
		return true
	}
	a.lane.mu.Lock()
	defer a.lane.mu.Unlock()
	return a.recorded.Load() && a.generation.Load() == a.lane.generation
}
