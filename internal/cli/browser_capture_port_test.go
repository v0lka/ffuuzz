package cli

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/browsercapture"
	"ffuuzz/internal/model"
	"github.com/rs/zerolog"
)

type browserPortFixtureListener struct {
	port    int
	closed  chan struct{}
	once    sync.Once
	accepts atomic.Int64
}

func (l *browserPortFixtureListener) Accept() (net.Conn, error) {
	l.accepts.Add(1)
	<-l.closed
	return nil, net.ErrClosed
}

func (l *browserPortFixtureListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *browserPortFixtureListener) Addr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: l.port}
}

func assertBrowserPortFixtureClosed(t *testing.T, listener *browserPortFixtureListener) {
	t.Helper()
	select {
	case <-listener.closed:
	default:
		t.Error("rejected proxy listener was retained", listener.port)
	}
	if listener.accepts.Load() != 0 {
		t.Error("unreserved proxy listener served connections", listener.port, listener.accepts.Load())
	}
}

func TestBrowserCaptureProxyPortReservationCancellationAndErrors(t *testing.T) {
	const id = "782f526a-d352-4b67-ad87-64d4463e459c"
	for _, phase := range []string{"before_listen", "reservation_error", "error_after_ack", "cancel_after_ack"} {
		t.Run(phase, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if phase == "before_listen" {
				cancel()
			}
			fixture := &browserPortFixtureListener{port: 18431, closed: make(chan struct{})}
			defer func() { _ = fixture.Close() }()
			listens, reserves := 0, 0
			failure := errors.New("reservation unavailable")
			reserve := func(call context.Context, captureID string, port int) (bool, error) {
				reserves++
				if call.Err() != nil || captureID != id || port != fixture.port {
					t.Error("reservation identity changed", captureID, port)
				}
				if phase == "reservation_error" {
					return false, failure
				}
				if phase == "error_after_ack" {
					return true, failure
				}
				cancel()
				return true, nil
			}
			listen := func(network, address string) (net.Listener, error) {
				listens++
				if network != "tcp4" || address != "127.0.0.1:0" {
					t.Error("manual proxy bind changed", network, address)
				}
				return fixture, nil
			}
			listener, err := listenBrowserCapture(ctx, id, reserve, listen)
			if listener != nil || err == nil {
				t.Fatal("unreserved listener was published", listener, err)
			}
			if phase == "before_listen" {
				if listens != 0 || reserves != 0 || !errors.Is(err, context.Canceled) {
					t.Fatal("canceled startup attempted a bind", listens, reserves, err)
				}
				return
			}
			if listens != 1 || reserves != 1 {
				t.Fatal("reservation failure was retried", listens, reserves)
			}
			if (phase == "reservation_error" || phase == "error_after_ack") && !errors.Is(err, failure) || phase == "cancel_after_ack" && !errors.Is(err, context.Canceled) {
				t.Fatal("reservation failure was lost", err)
			}
			assertBrowserPortFixtureClosed(t, fixture)
		})
	}
}

func TestBrowserCaptureProxyPortReservationCannotBeOmitted(t *testing.T) {
	binds := 0
	listen := func(string, string) (net.Listener, error) {
		binds++
		return nil, errors.New("unexpected bind")
	}
	listener, err := listenBrowserCapture(context.Background(), "782f526a-d352-4b67-ad87-64d4463e459c", nil, listen)
	if listener != nil || err == nil || binds != 0 {
		t.Fatal("missing ownership port fell back to an unreserved listener", listener, err, binds)
	}
}

func TestBrowserCaptureProxyPortReservationAttemptsAreBounded(t *testing.T) {
	var listeners []*browserPortFixtureListener
	reserves := 0
	listen := func(string, string) (net.Listener, error) {
		if len(listeners) == 64 {
			t.Error("port reservation exceeded 64 attempts")
			return nil, errors.New("fixture bind guard")
		}
		listener := &browserPortFixtureListener{port: 18500 + len(listeners), closed: make(chan struct{})}
		listeners = append(listeners, listener)
		return listener, nil
	}
	reserve := func(context.Context, string, int) (bool, error) { reserves++; return false, nil }
	listener, err := listenBrowserCapture(context.Background(), "782f526a-d352-4b67-ad87-64d4463e459c", reserve, listen)
	if listener != nil || err == nil || len(listeners) != 64 || reserves != 64 {
		t.Fatal("exhausted port scan was not bounded", listener, err, len(listeners), reserves)
	}
	for _, rejected := range listeners {
		assertBrowserPortFixtureClosed(t, rejected)
	}
}

func TestBrowserCaptureProxyPortReservationKeepsOnlyAcceptedListener(t *testing.T) {
	var listeners []*browserPortFixtureListener
	listen := func(string, string) (net.Listener, error) {
		listener := &browserPortFixtureListener{port: 18600 + len(listeners), closed: make(chan struct{})}
		listeners = append(listeners, listener)
		return listener, nil
	}
	reserve := func(_ context.Context, _ string, port int) (bool, error) { return port == 18601, nil }
	listener, err := listenBrowserCapture(context.Background(), "782f526a-d352-4b67-ad87-64d4463e459c", reserve, listen)
	if err != nil || len(listeners) != 2 {
		t.Fatal("accepted replacement port was lost", listener, err, len(listeners))
	}
	if listener != listeners[1] {
		t.Fatal("rejected listener was returned as the replacement")
	}
	assertBrowserPortFixtureClosed(t, listeners[0])
	defer func() { _ = listener.Close() }()
	select {
	case <-listeners[1].closed:
		t.Fatal("accepted listener was closed before use")
	default:
	}
	if listeners[1].accepts.Load() != 0 {
		t.Fatal("listener started serving before factory construction")
	}
}

type browserPersistentPortFixture struct {
	mu     sync.Mutex
	owners map[int]string
	denied atomic.Int64
}

func (p *browserPersistentPortFixture) reserve(ctx context.Context, id string, port int) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.owners[port] != "" {
		p.denied.Add(1)
		return false, nil
	}
	p.owners[port] = id
	return true, nil
}

func TestBrowserCaptureProxyStaleClientCannotCrossRestartPortReservation(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("fixture")) }))
	defer target.Close()
	cs := browserProxyCertStore(t)
	oldConfig, oldGate := browserProxyConfig(t, target.URL)
	reservations := &browserPersistentPortFixture{owners: make(map[int]string)}
	var oldListener net.Listener
	oldListen := func(network, address string) (net.Listener, error) {
		listener, err := net.Listen(network, address)
		oldListener = listener
		return listener, err
	}
	oldCaptures := make(chan model.Exchange, 2)
	oldEndpoint, err := browserCaptureProxyFactoryWithListener(cs, zerolog.Nop(), nil, nil, reservations.reserve, oldListen)(context.Background(), oldConfig, oldGate.authorize, func(exchange model.Exchange, _ *url.URL) error { oldCaptures <- exchange; return nil })
	if err != nil {
		t.Fatal(err)
	}
	// This fixture intentionally crashes the listener; cleanup must retain that failure.
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		var public *browsercapture.Error
		if err := oldEndpoint.Close(ctx); !errors.As(err, &public) || public.Code != "PROXY_FAILED" {
			t.Error("crashed proxy lost its terminal failure", err)
		}
	})
	oldClient := browserProxyClient(t, oldEndpoint, cs)
	response, err := oldClient.Get(target.URL + "/old")
	_ = browserProxyBody(t, response, err)
	if captured := browserProxyCaptured(t, oldCaptures); captured.Request.Path != "/old" {
		t.Fatal("old session did not capture its own traffic")
	}
	oldURL, _ := url.Parse(oldEndpoint.URL)
	oldPort, _ := strconv.Atoi(oldURL.Port())
	// A backend crash drops sockets but does not confirm the old browser's exit.
	oldClient.Transport.(*http.Transport).CloseIdleConnections()
	if err := oldListener.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-oldEndpoint.Done:
	case <-time.After(3 * time.Second):
		t.Fatal("crashed proxy did not publish its exit")
	}
	newConfig, newGate := browserProxyConfig(t, target.URL)
	var binds int
	var rejected net.Listener
	listen := func(network, address string) (net.Listener, error) {
		binds++
		if binds == 1 {
			listener, err := net.Listen(network, oldURL.Host)
			rejected = listener
			return listener, err
		}
		if binds > 64 {
			return nil, errors.New("fixture bind guard")
		}
		return net.Listen(network, address)
	}
	newCaptures := make(chan model.Exchange, 2)
	newEndpoint, err := browserCaptureProxyFactoryWithListener(cs, zerolog.Nop(), nil, nil, reservations.reserve, listen)(context.Background(), newConfig, newGate.authorize, func(exchange model.Exchange, _ *url.URL) error { newCaptures <- exchange; return nil })
	if err != nil {
		t.Fatal(err)
	}
	closeBrowserProxy(t, newEndpoint)
	newURL, _ := url.Parse(newEndpoint.URL)
	if binds < 2 || rejected == nil || newURL.Port() == oldURL.Port() || reservations.denied.Load() < 1 {
		t.Fatal("old browser proxy port was recycled", binds, oldEndpoint.URL, newEndpoint.URL, reservations.denied.Load())
	}
	if connection, err := net.DialTimeout("tcp", oldURL.Host, time.Second); err == nil {
		_ = connection.Close()
		t.Fatal("rejected old listener remained open")
	}
	response, err = oldClient.Get(target.URL + "/stale")
	if err == nil {
		_ = response.Body.Close()
		t.Fatal("stale browser reached a replacement capture session", response.StatusCode)
	}
	select {
	case <-newCaptures:
		t.Fatal("stale traffic contaminated new provenance")
	default:
	}
	if newGate.calls.Load() != 0 {
		t.Fatal("stale proxy traffic reached the new session gate", newGate.calls.Load())
	}
	fresh := browserProxyClient(t, newEndpoint, cs)
	response, err = fresh.Get(target.URL + "/fresh")
	_ = browserProxyBody(t, response, err)
	if captured := browserProxyCaptured(t, newCaptures); captured.Request.Path != "/fresh" {
		t.Fatal("fresh browser traffic was not retained", captured.Request.Path)
	}
	newPort, _ := strconv.Atoi(newURL.Port())
	reservations.mu.Lock()
	oldOwner, newOwner := reservations.owners[oldPort], reservations.owners[newPort]
	reservations.mu.Unlock()
	if oldOwner != oldConfig.ID || newOwner != newConfig.ID {
		t.Fatal("port reservations lost their immutable capture owners", oldOwner, newOwner)
	}
}
