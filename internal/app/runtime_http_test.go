package app

import (
	"context"
	"io"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

// Real HTTP draining must not wait for a handler whose work still needs canceling.
func TestRuntimeCancelsWorkBeforeDrainingActiveHTTPRequest(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	c := testComponents()
	var execution context.Context
	entered := make(chan struct{})
	var handlerFinished, databaseClosed atomic.Bool
	c.Engine = testEngine{start: func(ctx context.Context) { execution = ctx }, stop: func(context.Context) error { return nil }}
	server := &http.Server{
		ReadHeaderTimeout: time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			close(entered)
			select {
			case <-execution.Done():
				_, _ = io.WriteString(w, "work canceled")
			case <-req.Context().Done():
				t.Error("connection closed before work cancellation")
			}
			handlerFinished.Store(true)
		}),
	}
	defer func() { _ = server.Close() }()
	c.API = testServer{serve: func() error { return server.Serve(listener) }, stop: server.Shutdown}
	c.Database = testDatabase(func() error {
		if !handlerFinished.Load() {
			t.Error("database closed before the HTTP handler completed")
		}
		databaseClosed.Store(true)
		return nil
	})
	runtime, err := New(c, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- runtime.Run(ctx) }()
	client := &http.Client{Timeout: 3 * time.Second}
	defer client.CloseIdleConnections()
	response := make(chan error, 1)
	go func() {
		res, err := client.Get("http://" + listener.Addr().String())
		if err == nil {
			_, err = io.ReadAll(res.Body)
			_ = res.Body.Close()
		}
		response <- err
	}()
	requireSignal(t, entered)
	cancel()
	for _, completed := range []<-chan error{done, response} {
		select {
		case err := <-completed:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("active request prevented graceful shutdown")
		}
	}
	if !databaseClosed.Load() {
		t.Fatal("database was not released after HTTP drained")
	}
}
