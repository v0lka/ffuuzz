package cli

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/browsercapture"
	"ffuuzz/internal/model"
	"github.com/rs/zerolog"
)

// Inject exactly one accept failure; net/http decides whether retry is appropriate.
type browserFaultListener struct {
	net.Listener
	fault error
	calls atomic.Int64
}

func (l *browserFaultListener) Accept() (net.Conn, error) {
	if l.calls.Add(1) == 1 && l.fault != nil {
		return nil, l.fault
	}
	return l.Listener.Accept()
}

type browserTemporaryAcceptError struct{}

func (browserTemporaryAcceptError) Error() string   { return "temporary fixture accept failure" }
func (browserTemporaryAcceptError) Timeout() bool   { return false }
func (browserTemporaryAcceptError) Temporary() bool { return true }

// Permanent loop failure is observable, while temporary errors and planned Close stay healthy.
func TestBrowserCaptureProxyReportsAcceptOutcome(t *testing.T) {
	for _, phase := range []string{"permanent", "temporary", "normal"} {
		t.Run(phase, func(t *testing.T) {
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte("captured"))
			}))
			defer target.Close()
			cfg, gate := browserProxyConfig(t, target.URL)
			listener, err := net.Listen("tcp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = listener.Close() }()
			faulty := &browserFaultListener{Listener: listener}
			switch phase {
			case "permanent":
				faulty.fault = errors.New("private permanent accept failure")
			case "temporary":
				faulty.fault = browserTemporaryAcceptError{}
			}
			var logs bytes.Buffer
			var captures atomic.Int64
			cs := browserProxyCertStore(t)
			factory := browserCaptureProxyFactoryWithListener(cs, zerolog.New(&logs), nil, nil, browserProxyReserveFixturePort, func(string, string) (net.Listener, error) { return faulty, nil })
			endpoint, err := factory(context.Background(), cfg, gate.authorize, func(model.Exchange, *url.URL) error { captures.Add(1); return nil })
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if phase == "permanent" {
				select {
				case <-endpoint.Done:
				case <-ctx.Done():
					t.Fatal("proxy failure was not published")
				}
				var public *browsercapture.Error
				if !errors.As(endpoint.Err(), &public) || public.Code != "PROXY_FAILED" {
					t.Fatal("proxy exposed no safe failure", endpoint.Err())
				}
				if err := endpoint.Close(ctx); !errors.As(err, &public) || public.Code != "PROXY_FAILED" {
					t.Fatal("Close discarded the earlier loop failure", err)
				}
				return
			}
			client := browserProxyClient(t, endpoint, cs)
			response, err := client.Get(target.URL)
			if err != nil {
				_ = endpoint.Close(ctx)
				t.Fatal(err)
			}
			_ = response.Body.Close()
			if endpoint.Err() != nil {
				t.Fatal("live proxy reported failure", endpoint.Err())
			}
			select {
			case <-endpoint.Done:
				t.Fatal("temporary failure terminated the proxy")
			default:
			}
			if err := endpoint.Close(ctx); err != nil {
				t.Fatal("planned Close failed", err)
			}
			if endpoint.Err() != nil || logs.Len() != 0 || captures.Load() != 1 {
				t.Fatal("planned shutdown became a failure or lost capture", endpoint.Err(), logs.String(), captures.Load())
			}
		})
	}
}

// Count physical closes; net/http must own the listener even during early Stop.
type browserCloseListener struct {
	accepted chan struct{}
	closed   chan struct{}
	accept   sync.Once
	close    sync.Once
	closes   atomic.Int64
	closeErr error
}

func (l *browserCloseListener) Accept() (net.Conn, error) {
	l.accept.Do(func() { close(l.accepted) })
	<-l.closed
	return nil, net.ErrClosed
}

func (l *browserCloseListener) Close() error {
	l.closes.Add(1)
	first := false
	l.close.Do(func() {
		first = true
		close(l.closed)
	})
	if !first {
		return net.ErrClosed
	}
	return l.closeErr
}

func (*browserCloseListener) Addr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 18443}
}

func TestBrowserCaptureProxyClosesListenerOnce(t *testing.T) {
	wantFailure := errors.New("fixture listener close failed")
	cs := browserProxyCertStore(t)
	for _, tc := range []struct {
		name    string
		started bool
		readers int
		failure error
	}{
		{"immediate", false, 1, nil},
		{"serving", true, 1, nil},
		{"concurrent immediate", false, 8, nil},
		{"concurrent serving", true, 8, nil},
		{"real close failure", true, 8, wantFailure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listener := &browserCloseListener{accepted: make(chan struct{}), closed: make(chan struct{}), closeErr: tc.failure}
			cfg, gate := browserProxyConfig(t, "http://fixture.invalid/")
			factory := browserCaptureProxyFactoryWithListener(cs, zerolog.Nop(), nil, nil, browserProxyReserveFixturePort, func(string, string) (net.Listener, error) { return listener, nil })
			endpoint, err := factory(context.Background(), cfg, gate.authorize, func(model.Exchange, *url.URL) error { return nil })
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				cleanup, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer cancel()
				_ = endpoint.Close(cleanup)
			})
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if tc.started {
				select {
				case <-listener.accepted:
				case <-ctx.Done():
					t.Fatal("proxy did not begin accepting")
				}
			}
			results := make(chan error, tc.readers)
			for range tc.readers {
				go func() { results <- endpoint.Close(ctx) }()
			}
			for range tc.readers {
				if err := <-results; !errors.Is(err, tc.failure) {
					t.Errorf("Close returned %v, want %v", err, tc.failure)
				}
			}
			if err := endpoint.Close(ctx); !errors.Is(err, tc.failure) {
				t.Error("repeated Close changed its result", err)
			}
			if got := listener.closes.Load(); got != 1 {
				t.Errorf("listener closed %d times, want one owner", got)
			}
			select {
			case <-listener.closed:
			default:
				t.Error("Close retained the listener")
			}
			select {
			case <-endpoint.Done:
			default:
				t.Error("Close did not join Serve")
			}
			if err := endpoint.Err(); err != nil {
				t.Error("planned shutdown became an accept failure", err)
			}
		})
	}
}
