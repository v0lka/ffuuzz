package api

import (
	"context"
	"errors"
	"ffuuzz/internal/model"
	"github.com/gin-gonic/gin"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

type blockedSSEWriter struct {
	net.Conn
	headers  http.Header
	flushErr error
	deadline time.Time
}

func (w *blockedSSEWriter) Header() http.Header { return w.headers }
func (*blockedSSEWriter) WriteHeader(int)       {}
func (*blockedSSEWriter) Flush()                {}
func (w *blockedSSEWriter) FlushError() error   { return w.flushErr }
func (w *blockedSSEWriter) SetWriteDeadline(deadline time.Time) error {
	w.deadline = deadline
	return w.Conn.SetWriteDeadline(deadline)
}

// A reader that stops consuming data must not retain an observer indefinitely.
func TestSSEBackpressureHasPerFrameDeadline(t *testing.T) {
	server, client := net.Pipe()
	defer func() { _ = server.Close() }()
	defer func() { _ = client.Close() }()
	writer := &blockedSSEWriter{Conn: server, headers: make(http.Header)}
	ctx, _ := gin.CreateTestContext(writer)
	ctx.Request = httptest.NewRequest("GET", "/", nil)
	srv := newTestServer(t, func(cfg *testServerConfig) {
		cfg.Campaigns = &mockCampaignStore{getByIDFn: func(context.Context, string) (*model.Campaign, error) {
			return &model.Campaign{ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", Status: model.CampaignRunning}, nil
		}}
	})
	done := make(chan bool, 1)
	go func() { done <- srv.sendStatsEvent(ctx, "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa") }()
	select {
	case stopped := <-done:
		if !stopped {
			t.Fatal("blocked observer stayed subscribed")
		}
	case <-time.After(4 * time.Second):
		t.Fatal("SSE write was unbounded")
	}
	if writer.deadline.IsZero() {
		t.Fatal("frame deadline was not installed")
	}
}

// Gin's ordinary Flush hides errors; the underlying controller must retain them.
func TestSSEFlushErrorIsNotDiscarded(t *testing.T) {
	server, client := net.Pipe()
	defer func() { _ = server.Close() }()
	defer func() { _ = client.Close() }()
	cause := errors.New("peer disconnected")
	writer := &blockedSSEWriter{Conn: server, headers: make(http.Header), flushErr: cause}
	ctx, _ := gin.CreateTestContext(writer)
	ctx.Request = httptest.NewRequest("GET", "/", nil)
	if err := (&Server{}).flushSSE(ctx); !errors.Is(err, cause) {
		t.Fatal("flush failure hidden", err)
	}
}

func TestSSEObserverLimitRejectsBeforeStartingWork(t *testing.T) {
	srv := newTestServer(t, func(*testServerConfig) {})
	for i := 0; i < cap(srv.streamSlots); i++ {
		srv.streamSlots <- struct{}{}
	}
	response := httptest.NewRecorder()
	srv.router.ServeHTTP(response, httptest.NewRequest("GET", "/api/v1/campaigns/aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa/stream", nil))
	if response.Code != http.StatusTooManyRequests {
		t.Fatal("unbounded observers", response.Code)
	}
}
