package api

import (
	"context"
	"ffuuzz/internal/model"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// A database waiter must see the handler deadline, even before any socket write.
func TestReadExecutionDeadlineCancelsStorage(t *testing.T) {
	s := newTestServer(t, func(cfg *testServerConfig) {
		cfg.Recordings = &mockRecordingStore{listFn: func(ctx context.Context, _ int, _ int, _, _ string) ([]model.RecordingSession, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}}
	})
	defer func() { _ = s.Shutdown(context.Background()) }()
	w := httptest.NewRecorder()
	limitReadExecution(s.router, 10*time.Millisecond).ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/recordings", nil))
	if w.Code != http.StatusGatewayTimeout || !strings.Contains(w.Body.String(), `"TIMEOUT"`) {
		t.Fatal(w.Code, w.Body.String())
	}
}

func TestReadExecutionPreservesStreamingAndAcceptedCommandContexts(t *testing.T) {
	for _, tc := range []struct{ method, path string }{{"GET", "/mcp"}, {"GET", "/api/v1/campaigns/id/stream"}, {"GET", "/api/v1/autopilot/tasks/id/stream"}, {"POST", "/api/v1/campaigns/id/start"}, {"POST", "/api/v1/autopilot/tasks/id/start"}} {
		h := limitReadExecution(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			if _, ok := r.Context().Deadline(); ok {
				t.Error("unexpected command/stream deadline", tc)
			}
		}), time.Millisecond)
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(tc.method, tc.path, nil))
	}
}
