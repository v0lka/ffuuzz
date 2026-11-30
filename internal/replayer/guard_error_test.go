package replayer

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/traffic"
	"github.com/rs/zerolog"
)

type guardErrorTransport func(*http.Request) (*http.Response, error)

func (f guardErrorTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func guardErrorSession() model.RecordingSession {
	return model.RecordingSession{Entries: []model.Exchange{
		{Request: model.RequestData{Method: "GET", Path: "/first"}, ReplayState: &model.ReplayState{StopOnFailure: true}},
		{Request: model.RequestData{Method: "GET", Path: "/second"}},
	}}
}

func TestGuardErrorAbortsSessionBeforeNegativeObservation(t *testing.T) {
	denied := errors.New("application permission denied")
	for _, mode := range []string{"check", "admit", "redirect", "invalid_admission"} {
		t.Run(mode, func(t *testing.T) {
			var wire atomic.Int64
			guard := &traffic.HTTPGuard{}
			expected, calls := denied, int64(0)
			switch mode {
			case "check":
				guard.Check = func(context.Context, *http.Request) error { return denied }
			case "admit":
				guard.Admit = func(context.Context, *http.Request) (func(), error) { return nil, denied }
			case "redirect":
				guard.CheckRedirect = func(*http.Request, []*http.Request) error { return denied }
				calls = 1
			case "invalid_admission":
				guard.Lane = traffic.New(1, 100)
				expected = traffic.ErrHTTPAdmissionChanged
			}
			rep := New(&http.Client{Transport: guardErrorTransport(func(req *http.Request) (*http.Response, error) {
				wire.Add(1)
				return &http.Response{StatusCode: http.StatusFound, Header: http.Header{"Location": {"/redirected"}}, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
			})}, zerolog.Nop())
			if mode == "invalid_admission" {
				// Bypassing the shared lane must never create transport authority.
				rep.Traffic = &TrafficPolicy{Acquire: func(context.Context) (func(), error) { return func() {}, nil }}
			}
			ctx := traffic.WithHTTPGuard(context.Background(), guard)
			results, err := rep.ReplaySession(ctx, guardErrorSession(), "http://guard.test", nil, nil)
			defer model.ReleaseExchangeResults(results)
			var guarded *traffic.HTTPGuardError
			if !errors.As(err, &guarded) || !errors.Is(err, expected) || len(results) != 1 || wire.Load() != calls {
				t.Fatal("guard denial became a successful session", err, len(results), wire.Load())
			}
			if !errors.Is(results[0].Err, expected) || results[0].RequestSent {
				t.Fatal("denied request result lost its provenance", results[0].Err, results[0].RequestSent)
			}
		})
	}
}

func TestGuardErrorRestoresDenialAfterHiddenTransportRetry(t *testing.T) {
	denied := errors.New("shared attempt budget exhausted")
	var admitted atomic.Int64
	guard := &traffic.HTTPGuard{Admit: func(context.Context, *http.Request) (func(), error) {
		if admitted.Add(1) == 2 {
			return nil, denied
		}
		return nil, nil
	}}
	rep := New(&http.Client{Transport: guardErrorTransport(func(req *http.Request) (*http.Response, error) {
		trace := httptrace.ContextClientTrace(req.Context())
		trace.GetConn(req.URL.Host)
		trace.WroteRequest(httptrace.WroteRequestInfo{})
		trace.GetConn(req.URL.Host) // net/http's implicit retry asks for another admission.
		return nil, req.Context().Err()
	})}, zerolog.Nop())
	results, err := rep.ReplaySession(traffic.WithHTTPGuard(context.Background(), guard), guardErrorSession(), "http://guard.test", nil, nil)
	defer model.ReleaseExchangeResults(results)
	var guarded *traffic.HTTPGuardError
	if !errors.As(err, &guarded) || !errors.Is(err, denied) || admitted.Load() != 2 || len(results) != 1 {
		t.Fatal("retry cancellation hid the admission denial", err, admitted.Load(), len(results))
	}
}

func TestGuardErrorKeepsTargetTransportFailuresAsObservations(t *testing.T) {
	for _, guarded := range []bool{false, true} {
		for _, timeout := range []bool{false, true} {
			name := "manual"
			if guarded {
				name = "guarded"
			}
			if timeout {
				name += "_target_timeout"
			}
			t.Run(name, func(t *testing.T) {
				failure := errors.New("target connection failed")
				client := &http.Client{Timeout: 10 * time.Millisecond, Transport: guardErrorTransport(func(req *http.Request) (*http.Response, error) {
					if timeout {
						httptrace.ContextClientTrace(req.Context()).WroteRequest(httptrace.WroteRequestInfo{})
						<-req.Context().Done()
						return nil, req.Context().Err()
					}
					return nil, failure
				})}
				ctx := context.Background()
				if guarded {
					ctx = traffic.WithHTTPGuard(ctx, &traffic.HTTPGuard{Context: context.Background()})
				}
				results, err := New(client, zerolog.Nop()).ReplaySession(ctx, guardErrorSession(), "http://guard.test", nil, nil)
				defer model.ReleaseExchangeResults(results)
				if err != nil || len(results) != 1 || results[0].Err == nil {
					t.Fatal("target failure changed session semantics", err, len(results))
				}
				if timeout {
					failure = context.DeadlineExceeded
				}
				var guardErr *traffic.HTTPGuardError
				if errors.As(results[0].Err, &guardErr) || !errors.Is(results[0].Err, failure) || results[0].RequestSent != timeout {
					t.Fatal("target failure classified as an application guard denial", results[0].Err)
				}
			})
		}
	}
}

type guardErrorBody struct {
	ctx     context.Context
	reading chan struct{}
	once    sync.Once
}

func (b *guardErrorBody) Read([]byte) (int, error) {
	b.once.Do(func() { close(b.reading) })
	<-b.ctx.Done()
	return 0, b.ctx.Err()
}

func (*guardErrorBody) Close() error { return nil }

func TestGuardErrorPropagatesTrustedStopDuringResponseBody(t *testing.T) {
	for _, inherited := range []bool{false, true} {
		for _, cause := range []error{context.Canceled, context.DeadlineExceeded} {
			name := cause.Error()
			if inherited {
				name += "_inherited_root"
			}
			t.Run(name, func(t *testing.T) {
				root, stop := context.WithCancelCause(context.Background())
				defer stop(context.Canceled)
				parent := context.Background()
				if inherited {
					parent = root
				}
				var settled atomic.Int64
				ctx := traffic.WithHTTPGuard(parent, &traffic.HTTPGuard{Context: root, Admit: func(context.Context, *http.Request) (func(), error) {
					return func() { settled.Add(1) }, nil
				}})
				reading := make(chan struct{})
				rep := New(&http.Client{Transport: guardErrorTransport(func(req *http.Request) (*http.Response, error) {
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: &guardErrorBody{ctx: req.Context(), reading: reading}, Request: req}, nil
				})}, zerolog.Nop())
				done := make(chan error, 1)
				go func() {
					results, err := rep.ReplaySession(ctx, guardErrorSession(), "http://guard.test", nil, nil)
					model.ReleaseExchangeResults(results)
					done <- err
				}()
				select {
				case <-reading:
				case <-time.After(time.Second):
					t.Fatal("body did not start")
				}
				if settled.Load() != 0 {
					t.Fatal("request lease released while body still active")
				}
				stop(cause)
				select {
				case err := <-done:
					var guarded *traffic.HTTPGuardError
					if !errors.As(err, &guarded) || !errors.Is(err, cause) || settled.Load() != 1 {
						t.Fatal("Stop lost or lease leaked", err, settled.Load())
					}
				case <-time.After(time.Second):
					t.Fatal("Stop did not finish response body")
				}
			})
		}
	}
}
