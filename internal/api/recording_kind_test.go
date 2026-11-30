package api

import (
	"context"
	"ffuuzz/internal/model"
	"net/http/httptest"
	"strings"
	"testing"
)

// Classification changes interpretation, never rewrites the captured payload.
func TestClassifyRecordingBoundary(t *testing.T) {
	for _, tc := range []struct {
		body   string
		status int
	}{
		{`{"kind":"independent"}`, 200}, {`{"kind":"scenario"}`, 200},
		{`{"kind":"unclassified"}`, 400}, {`{"kind":"wrong"}`, 400}, {`{}`, 400},
	} {
		writes := 0
		server := newTestServer(t, func(c *testServerConfig) {
			c.Recordings = &mockRecordingStore{setKindFn: func(_ context.Context, id string, kind model.RecordingKind) (*model.RecordingSession, error) {
				writes++
				return &model.RecordingSession{ID: id, Kind: kind, Source: "legacy", EntryCount: 3}, nil
			}}
		})
		request := httptest.NewRequest("PATCH", "/api/v1/recordings/11111111-1111-1111-1111-111111111111/kind", strings.NewReader(tc.body))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		server.router.ServeHTTP(response, request)
		if response.Code != tc.status || (writes == 1) != (tc.status == 200) {
			t.Fatal(tc.body, response.Code, response.Body.String(), writes)
		}
	}
}
