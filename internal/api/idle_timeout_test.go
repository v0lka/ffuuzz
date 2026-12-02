package api

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

// Idle sockets expire while an active streaming response can outlive that limit.
func TestIdleTimeoutPreservesActiveStreams(t *testing.T) {
	s := newTestServer(t, func(cfg *testServerConfig) { cfg.Addr = "127.0.0.1:0" })
	if s.httpServer.IdleTimeout != time.Minute || s.httpServer.WriteTimeout != 0 {
		t.Fatalf("unsafe timeouts: idle=%v write=%v", s.httpServer.IdleTimeout, s.httpServer.WriteTimeout)
	}
	s.httpServer.IdleTimeout = 40 * time.Millisecond
	s.httpServer.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/stream" {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: first\n\n")
			w.(http.Flusher).Flush()
			time.Sleep(3 * s.httpServer.IdleTimeout)
			_, _ = io.WriteString(w, "data: last\n\n")
		}
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.httpServer.Close() })
	go func() { _ = s.httpServer.Serve(listener) }()
	conn, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err = io.WriteString(conn, "GET / HTTP/1.1\r\nHost: localhost\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(conn)
	response, err := http.ReadResponse(reader, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, response.Body)
	_ = response.Body.Close()
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := reader.ReadByte(); err != io.EOF {
		t.Fatalf("idle connection remained open: %v", err)
	}
	client := &http.Client{Timeout: 2 * time.Second}
	defer client.CloseIdleConnections()
	response, err = client.Get("http://" + listener.Addr().String() + "/stream")
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil || !strings.Contains(string(body), "data: last") {
		t.Fatalf("stream interrupted: %s %v", body, err)
	}
}
