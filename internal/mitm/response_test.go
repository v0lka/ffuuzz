package mitm

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	"ffuuzz/internal/recorder"
	"github.com/rs/zerolog"
)

type responseCapture struct {
	record func(*recorder.TxRecord) error
}

func (r responseCapture) Record(tx *recorder.TxRecord) error { return r.record(tx) }
func (responseCapture) Close() error                         { return nil }

// Use a real client so server buffering and chunk termination remain observable.
func responseProxyClient(t *testing.T, capture responseCapture) *http.Client {
	t.Helper()
	proxy := New(Config{Recorder: capture, MaxBodyBytes: 4096, Logger: zerolog.Nop()})
	listener := httptest.NewServer(proxy)
	u, err := url.Parse(listener.URL)
	if err != nil {
		t.Fatal(err)
	}
	transport := &http.Transport{Proxy: http.ProxyURL(u)}
	t.Cleanup(func() {
		transport.CloseIdleConnections()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := proxy.Shutdown(ctx); err != nil {
			t.Error(err)
		}
		listener.Close()
	})
	return &http.Client{Transport: transport, Timeout: 3 * time.Second}
}

func responseCaptureResult(t *testing.T, captured <-chan *recorder.TxRecord) *recorder.TxRecord {
	t.Helper()
	select {
	case tx := <-captured:
		return tx
	case <-time.After(3 * time.Second):
		t.Fatal("response capture did not finish")
		return nil
	}
}

func TestInterruptedResponseIsRecordedAsIncomplete(t *testing.T) {
	for _, chunked := range []bool{false, true} {
		t.Run(map[bool]string{false: "content_length", true: "chunked"}[chunked], func(t *testing.T) {
			checkInterruptedResponse(t, chunked)
		})
	}
}

func checkInterruptedResponse(t *testing.T, chunked bool) {
	captured := make(chan *recorder.TxRecord, 1)
	client := responseProxyClient(t, responseCapture{record: func(tx *recorder.TxRecord) error { captured <- tx; return nil }})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if !chunked {
			w.Header().Set("Content-Length", "20")
		}
		_, _ = io.WriteString(w, "short")
		if chunked {
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler)
		}
	}))
	defer upstream.Close()
	resp, err := client.Get(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !errors.Is(err, io.ErrUnexpectedEOF) || string(body) != "short" || resp.StatusCode != http.StatusOK {
		t.Fatal("upstream interruption was misrepresented", resp.StatusCode, string(body), err)
	}
	tx := responseCaptureResult(t, captured)
	stored, err := base64.StdEncoding.DecodeString(tx.RespBody)
	if err != nil || !tx.RespTrunc || string(stored) != "short" {
		t.Fatal("partial recording was marked complete", tx.RespTrunc, string(stored), err)
	}
}

func TestSSEProgressDoesNotWaitForNextEventOrCapture(t *testing.T) {
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	captured := make(chan *recorder.TxRecord, 1)
	client := responseProxyClient(t, responseCapture{record: func(tx *recorder.TxRecord) error { captured <- tx; return nil }})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		_, _ = io.WriteString(w, "data: first\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-release:
			_, _ = io.WriteString(w, "data: last\n\n")
		case <-r.Context().Done():
		}
	}))
	defer upstream.Close()
	resp, err := client.Get(upstream.URL)
	if err != nil {
		t.Fatal("first SSE event was buffered", err)
	}
	defer func() { _ = resp.Body.Close() }()
	reader := bufio.NewReader(resp.Body)
	line, err := reader.ReadString('\n')
	if err != nil || line != "data: first\n" {
		t.Fatal("SSE progress was lost", line, err)
	}
	select {
	case <-captured:
		t.Fatal("capture finished before the upstream stream")
	default:
	}
	unblock()
	if _, err := io.ReadAll(reader); err != nil {
		t.Fatal(err)
	}
	if tx := responseCaptureResult(t, captured); tx.RespTrunc {
		t.Fatal("complete SSE response marked truncated")
	}
}

func TestKnownLengthResponseArrivesBeforeSlowCaptureFinishes(t *testing.T) {
	release, entered := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	client := responseProxyClient(t, responseCapture{record: func(*recorder.TxRecord) error {
		close(entered)
		<-release
		return errors.New("synthetic capture failure")
	}})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "4")
		_, _ = io.WriteString(w, "done")
	}))
	defer upstream.Close()
	resp, err := client.Get(upstream.URL)
	if err != nil {
		t.Fatal("capture delayed response headers", err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusOK || string(body) != "done" {
		t.Fatal("capture delayed or replaced the response", err, string(body))
	}
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("capture was detached or skipped")
	}
}

func TestConnectionNominatedHeadersStayOnTheirOwnHop(t *testing.T) {
	captured := make(chan *recorder.TxRecord, 1)
	client := responseProxyClient(t, responseCapture{record: func(tx *recorder.TxRecord) error { captured <- tx; return nil }})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Request-Hop") != "" || r.Header.Get("X-Retained") != "yes" {
			t.Error("request headers crossed the wrong hop", r.Header)
		}
		w.Header().Set("Connection", "X-Response-Hop")
		w.Header().Set("X-Response-Hop", "PRIVATE_HOP")
		w.Header().Set("X-Retained", "yes")
		_, _ = io.WriteString(w, "response")
	}))
	defer upstream.Close()
	req, err := http.NewRequest(http.MethodGet, upstream.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Connection", "X-Request-Hop")
	req.Header.Set("X-Request-Hop", "PRIVATE_HOP")
	req.Header.Set("X-Retained", "yes")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.Header.Get("X-Response-Hop") != "" || resp.Header.Get("X-Retained") != "yes" {
		t.Fatal("response headers crossed the wrong hop", resp.Header)
	}
	tx := responseCaptureResult(t, captured)
	if http.Header(tx.ReqHeaders).Get("X-Request-Hop") != "" || http.Header(tx.RespHeaders).Get("X-Response-Hop") != "" {
		t.Fatal("hop-only headers entered replay data")
	}
}
