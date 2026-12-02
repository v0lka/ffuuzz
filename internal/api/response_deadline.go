package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"ffuuzz/internal/privatetemp"
)

// Streaming transports own frame deadlines; ordinary responses have a total write budget.
func limitResponseWrites(next http.Handler, timeout time.Duration) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/mcp" || controlStreamPath(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		budget := timeout
		if r.URL.Path == "/api/v1/recordings/export" {
			budget = 2 * time.Minute
		}
		controller := http.NewResponseController(w)
		err := controller.SetWriteDeadline(time.Now().Add(budget))
		if err != nil && !errors.Is(err, http.ErrNotSupported) {
			return
		}
		// Drain the cancellation callback before clearing deadlines for keep-alive reuse.
		done := make(chan struct{})
		stop := context.AfterFunc(r.Context(), func() { _ = controller.SetWriteDeadline(time.Now()); close(done) })
		defer func() {
			if !stop() {
				<-done
			}
			_ = controller.SetWriteDeadline(time.Time{})
		}()
		next.ServeHTTP(w, r)
	})
}

// Runtime cancellation must interrupt a blocked download before shutdown waits.
func cancelResponseWrite(ctx context.Context, writer http.ResponseWriter) func() {
	controller := sseController(writer)
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { _ = controller.SetWriteDeadline(time.Now()); close(done) })
	return func() {
		if !stop() {
			<-done
		}
	}
}

func (s *Server) exportError(c *gin.Context, err error) {
	if errors.Is(err, privatetemp.ErrLimit) {
		errorResponse(c, 413, "EXPORT_LIMIT", "temporary export capacity or file limit reached")
		return
	}
	s.internalError(c, "EXPORT_FAILED", err)
}

// Execution deadlines release database queries and pool waiters, not only sockets.
// Streaming transports and accepted command execution retain their own lifetimes.
func limitReadExecution(next http.Handler, timeout time.Duration) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if (r.Method != http.MethodGet && r.Method != http.MethodHead) || r.URL.Path == "/mcp" || controlStreamPath(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		budget := timeout
		if r.URL.Path == "/api/v1/recordings/export" {
			budget = 2 * time.Minute
		}
		if r.URL.Path == "/healthz" {
			budget = min(budget, 2*time.Second)
		}
		ctx, cancel := context.WithTimeout(r.Context(), budget)
		defer cancel()
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func controlStreamPath(path string) bool {
	return (strings.HasPrefix(path, "/api/v1/campaigns/") || strings.HasPrefix(path, "/api/v1/autopilot/tasks/")) && strings.HasSuffix(path, "/stream")
}
