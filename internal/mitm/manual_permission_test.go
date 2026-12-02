package mitm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/recorder"
	"github.com/rs/zerolog"
)

func manualPermissionPipeDial(t *testing.T, serve func(net.Conn, *http.Request)) func(context.Context, string, string) (net.Conn, error) {
	t.Helper()
	var peers sync.WaitGroup
	t.Cleanup(peers.Wait)
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if network != "tcp" || address != "upstream.invalid:80" {
			return nil, errors.New("unexpected fixture destination")
		}
		client, server := net.Pipe()
		if err := server.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
			_ = client.Close()
			_ = server.Close()
			return nil, err
		}
		peers.Add(1)
		go func() {
			defer peers.Done()
			defer func() { _ = server.Close() }()
			request, err := http.ReadRequest(bufio.NewReader(server))
			if err != nil {
				t.Error("fixture request could not be read", err)
				return
			}
			defer func() { _ = request.Body.Close() }()
			serve(server, request)
		}()
		return client, nil
	}
}

func closeManualPermissionProxy(t *testing.T, proxy *Proxy) {
	t.Helper()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := proxy.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	})
}

func TestManualPermissionKeepsFullResponseAndCaptureLimit(t *testing.T) {
	body := strings.Repeat("upstream body", 4096)
	var captured *recorder.TxRecord
	var authorized, admitted atomic.Int32
	proxy := New(Config{
		MaxBodyBytes: 64, Logger: zerolog.Nop(), ForwardTimeout: time.Second,
		AuthorizeRequest: func(context.Context, *http.Request) error { authorized.Add(1); return nil },
		AcquireForward:   func(context.Context) (func(), error) { admitted.Add(1); return func() {}, nil },
		Recorder:         responseCapture{record: func(tx *recorder.TxRecord) error { captured = tx; return nil }},
		DialContext: manualPermissionPipeDial(t, func(conn net.Conn, request *http.Request) {
			if request.Header.Get("Upgrade") != "" {
				t.Error("unexpected upgrade reached fixture")
			}
			_, _ = fmt.Fprintf(conn, "HTTP/1.1 200 OK\r\nConnection: close\r\nContent-Length: %d\r\n\r\n%s", len(body), body)
		}),
	})
	closeManualPermissionProxy(t, proxy)
	response := httptest.NewRecorder()
	proxy.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "http://upstream.invalid/body", nil))
	if response.Code != http.StatusOK || response.Body.String() != body || response.Header().Get("Content-Length") != fmt.Sprint(len(body)) {
		t.Fatal("permission hook changed the client's response", response.Code, response.Body.Len())
	}
	if authorized.Load() != 1 || admitted.Load() != 1 || captured == nil {
		t.Fatal("permission or forwarding admission was skipped")
	}
	stored, err := base64.StdEncoding.DecodeString(captured.RespBody)
	if err != nil || string(stored) != body[:64] || !captured.RespTrunc {
		t.Fatal("capture limit changed", len(stored), captured.RespTrunc, err)
	}
}

func TestManualPermissionPreservesBeforeForwardCrawlLimit(t *testing.T) {
	body := strings.Repeat("x", 1024)
	var captured *recorder.TxRecord
	var order []string
	proxy := New(Config{
		MaxBodyBytes: 8, Logger: zerolog.Nop(), ForwardTimeout: time.Second,
		AuthorizeRequest: func(context.Context, *http.Request) error { order = append(order, "permission"); return nil },
		BeforeForward:    func(context.Context, *http.Request) error { order = append(order, "crawl"); return nil },
		AcquireForward:   func(context.Context) (func(), error) { order = append(order, "admission"); return func() {}, nil },
		Recorder:         responseCapture{record: func(tx *recorder.TxRecord) error { captured = tx; return nil }},
		DialContext: manualPermissionPipeDial(t, func(conn net.Conn, _ *http.Request) {
			_, _ = fmt.Fprintf(conn, "HTTP/1.1 200 OK\r\nConnection: close\r\nContent-Length: %d\r\n\r\n%s", len(body), body)
		}),
	})
	closeManualPermissionProxy(t, proxy)
	response := httptest.NewRecorder()
	proxy.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "http://upstream.invalid/body", nil))
	if response.Code != http.StatusOK || response.Body.String() != body[:9] || response.Header().Get("Content-Length") != "" {
		t.Fatal("existing crawl forwarding limit changed", response.Code, response.Body.Len(), response.Header())
	}
	if strings.Join(order, ",") != "permission,crawl,admission" || captured == nil || !captured.RespTrunc {
		t.Fatal("existing crawl hooks or capture were changed", order, captured)
	}
	stored, err := base64.StdEncoding.DecodeString(captured.RespBody)
	if err != nil || string(stored) != body[:8] {
		t.Fatal("existing crawl capture limit changed", len(stored), err)
	}
}

type manualPermissionFlusher struct {
	*httptest.ResponseRecorder
	first chan struct{}
	once  sync.Once
}

func (w *manualPermissionFlusher) Flush() {
	w.ResponseRecorder.Flush()
	w.once.Do(func() { close(w.first) })
}

func TestManualPermissionKeepsSSEProgressAndFullDelivery(t *testing.T) {
	first, last := "data: first\n\n", "data: last\n\n"
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	captured := make(chan *recorder.TxRecord, 1)
	proxy := New(Config{
		MaxBodyBytes: 8, Logger: zerolog.Nop(), ForwardTimeout: 3 * time.Second,
		AuthorizeRequest: func(context.Context, *http.Request) error { return nil },
		Recorder:         responseCapture{record: func(tx *recorder.TxRecord) error { captured <- tx; return nil }},
		DialContext: manualPermissionPipeDial(t, func(conn net.Conn, _ *http.Request) {
			_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\nConnection: close\r\nContent-Type: text/event-stream\r\nTransfer-Encoding: chunked\r\n\r\n")
			_, _ = fmt.Fprintf(conn, "%x\r\n%s\r\n", len(first), first)
			<-release
			_, _ = fmt.Fprintf(conn, "%x\r\n%s\r\n0\r\n\r\n", len(last), last)
		}),
	})
	closeManualPermissionProxy(t, proxy)
	response := &manualPermissionFlusher{ResponseRecorder: httptest.NewRecorder(), first: make(chan struct{})}
	done := make(chan struct{})
	go func() {
		defer close(done)
		proxy.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "http://upstream.invalid/events", nil))
	}()
	select {
	case <-response.first:
	case <-time.After(time.Second):
		t.Fatal("permission hook buffered SSE progress")
	}
	if response.Body.String() != first {
		t.Fatal("first SSE event changed", response.Body.String())
	}
	select {
	case <-captured:
		t.Fatal("capture finished before the upstream stream")
	default:
	}
	unblock()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("permission stream did not finish")
	}
	if response.Code != http.StatusOK || response.Body.String() != first+last {
		t.Fatal("permission hook limited the SSE response", response.Code, response.Body.String())
	}
	stored := <-captured
	if !stored.RespTrunc {
		t.Fatal("SSE capture lost its independent size limit")
	}
}

func TestManualPermissionDenialPrecedesForwardingAndSeesUpgrade(t *testing.T) {
	for _, upgrade := range []bool{false, true} {
		t.Run(fmt.Sprint(upgrade), func(t *testing.T) {
			var logs bytes.Buffer
			var authorized, beforeForward, admitted, dialed, recorded int
			proxy := New(Config{
				Logger: zerolog.New(&logs),
				AuthorizeRequest: func(_ context.Context, request *http.Request) error {
					authorized++
					if upgrade && (request.Header.Get("Connection") != "Upgrade" || request.Header.Get("Upgrade") != "websocket") {
						t.Error("permission hook could not inspect the original upgrade headers")
					}
					return errors.New("private policy failure: PRIVATE_TOKEN http://private.invalid/route")
				},
				BeforeForward:  func(context.Context, *http.Request) error { beforeForward++; return nil },
				AcquireForward: func(context.Context) (func(), error) { admitted++; return func() {}, nil },
				DialContext: func(context.Context, string, string) (net.Conn, error) {
					dialed++
					return nil, errors.New("unexpected dial")
				},
				Recorder: responseCapture{record: func(*recorder.TxRecord) error { recorded++; return nil }},
			})
			closeManualPermissionProxy(t, proxy)
			request := httptest.NewRequest(http.MethodGet, "http://upstream.invalid/private?token=PRIVATE_TOKEN", nil)
			if upgrade {
				request.Header.Set("Connection", "Upgrade")
				request.Header.Set("Upgrade", "websocket")
			}
			response := httptest.NewRecorder()
			proxy.ServeHTTP(response, request)
			if response.Code != http.StatusForbidden || response.Body.String() != "manual capture request blocked\n" {
				t.Fatal("permission failure was not generic", response.Code, response.Body.String())
			}
			if authorized != 1 || beforeForward != 0 || admitted != 0 || dialed != 0 || recorded != 0 {
				t.Fatal("denied request reached forwarding", authorized, beforeForward, admitted, dialed, recorded)
			}
			if response.Header().Get("X-FFUUZZ-Crawl-Blocked") != "" || logs.Len() != 0 {
				t.Fatal("permission failure inherited crawler behavior or disclosed diagnostics", response.Header(), logs.String())
			}
		})
	}
}

type manualPermissionHijacker struct {
	*httptest.ResponseRecorder
	hijacked bool
}

func (w *manualPermissionHijacker) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	w.hijacked = true
	return nil, nil, errors.New("unexpected hijack")
}

func TestManualPermissionConnectDeniedBeforeHijack(t *testing.T) {
	var logs bytes.Buffer
	var authority string
	var admitted, dialed int
	proxy := New(Config{
		Logger: zerolog.New(&logs),
		AuthorizeConnect: func(_ context.Context, target string) error {
			authority = target
			return errors.New("PRIVATE_CONNECT_FAILURE")
		},
		AcquireForward: func(context.Context) (func(), error) { admitted++; return func() {}, nil },
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			dialed++
			return nil, errors.New("unexpected dial")
		},
	})
	closeManualPermissionProxy(t, proxy)
	response := &manualPermissionHijacker{ResponseRecorder: httptest.NewRecorder()}
	request := httptest.NewRequest(http.MethodConnect, "upstream.invalid:8443", nil)
	proxy.ServeHTTP(response, request)
	if response.Code != http.StatusForbidden || response.Body.String() != "manual capture request blocked\n" || authority != "upstream.invalid:8443" {
		t.Fatal("CONNECT permission was not enforced", response.Code, response.Body.String(), authority)
	}
	if response.hijacked || admitted != 0 || dialed != 0 || logs.Len() != 0 {
		t.Fatal("denied CONNECT acquired resources or disclosed diagnostics", response.hijacked, admitted, dialed, logs.String())
	}
}

func TestManualPermissionClientIOTimeoutDefaultsAndOverride(t *testing.T) {
	for _, item := range []struct {
		configured time.Duration
		want       time.Duration
	}{{0, 30 * time.Second}, {-time.Second, 30 * time.Second}, {time.Hour, time.Hour}} {
		proxy := &Proxy{cfg: Config{ClientIOTimeout: item.configured}}
		if timeout := proxy.clientIOTimeout(); timeout != item.want {
			t.Fatal("active client I/O bound changed", item.configured, timeout, item.want)
		}
	}
}
