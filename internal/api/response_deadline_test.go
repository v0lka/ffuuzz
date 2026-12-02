package api

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// A real slow socket must release the handler; ResponseRecorder cannot prove this.
func TestResponseDeadlineReleasesStalledDownloader(t *testing.T) {
	done := make(chan error, 1)
	server := httptest.NewServer(limitResponseWrites(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		_, err := io.CopyN(w, bytes.NewReader(make([]byte, 32<<20)), 32<<20)
		done <- err
	}), 50*time.Millisecond))
	defer server.Close()
	conn, err := net.Dial("tcp", server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := io.WriteString(conn, "GET /download HTTP/1.1\r\nHost: localhost\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("stalled download unexpectedly completed")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("stalled writer retained handler")
	}
}
func TestResponseDeadlineClearsForKeepAliveAndPreservesSSE(t *testing.T) {
	handler := limitResponseWrites(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if controlStreamPath(r.URL.Path) {
			time.Sleep(90 * time.Millisecond)
		}
		_, _ = io.WriteString(w, "ok")
	}), 30*time.Millisecond)
	server := httptest.NewServer(handler)
	defer server.Close()
	client := server.Client()
	client.Timeout = time.Second
	for _, path := range []string{"/one", "/api/v1/campaigns/x/stream", "/api/v1/autopilot/tasks/x/stream", "/two"} {
		response, err := client.Get(server.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if err != nil || string(b) != "ok" {
			t.Fatal(string(b), err)
		}
	}
}

// Shutdown must interrupt a socket write without waiting for the download timeout.
func TestRuntimeCancellationInterruptsDownload(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	entered, done := make(chan struct{}), make(chan error, 1)
	server := httptest.NewServer(limitResponseWrites(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer cancelResponseWrite(ctx, w)()
		close(entered)
		_, err := io.CopyN(w, bytes.NewReader(make([]byte, 32<<20)), 32<<20)
		done <- err
	}), time.Minute))
	defer server.Close()
	conn, err := net.Dial("tcp", server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := io.WriteString(conn, "GET /download HTTP/1.1\r\nHost: localhost\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	<-entered
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("canceled socket write completed")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("shutdown retained download handler")
	}
}

// A stalled upload must release runtime admission when shutdown cancels its lease.
func TestRuntimeCancellationInterruptsUpload(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	entered, done := make(chan struct{}), make(chan error, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer cancelUploadRead(ctx, w)()
		close(entered)
		_, err := io.Copy(io.Discard, r.Body)
		done <- err
	}))
	defer server.Close()
	conn, err := net.Dial("tcp", server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := io.WriteString(conn, "POST /upload HTTP/1.1\r\nHost: localhost\r\nContent-Length: 100000\r\n\r\nx"); err != nil {
		t.Fatal(err)
	}
	<-entered
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("partial upload accepted")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("shutdown retained upload")
	}
}
