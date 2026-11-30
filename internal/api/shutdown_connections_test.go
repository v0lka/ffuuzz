package api

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// Aborted clients may leave preconnected TCP sockets without an HTTP request.
func TestAPIShutdownDoesNotWaitForAnUnstartedRequest(t *testing.T) {
	api := newTestServer(t)
	server := httptest.NewUnstartedServer(api.httpServer.Handler)
	server.Config = api.httpServer
	entered := make(chan struct{}, 1)
	track := server.Config.ConnState
	server.Config.ConnState = func(conn net.Conn, state http.ConnState) {
		track(conn, state)
		if state == http.StateNew {
			select {
			case entered <- struct{}{}:
			default:
			}
		}
	}
	server.Start()
	defer server.Close()
	conn, err := net.DialTimeout("tcp", server.Listener.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("TCP socket was not accepted")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := api.Shutdown(ctx); err != nil {
		t.Fatal("unstarted request exhausted shutdown budget", err)
	}
}
