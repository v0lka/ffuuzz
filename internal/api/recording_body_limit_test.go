package api

import (
	"context"
	"ffuuzz/internal/model"
	"net/http/httptest"
	"testing"
)

// Invalid limits fail before storage, rather than silently selecting complete bodies.
func TestRecordingBodyLimitValidation(t *testing.T) {
	for _, raw := range []string{"-1", "bad", "999999999999999999999999", "0", "1", "2", "3", "4", "1024"} {
		reads := 0
		server := newTestServer(t, func(cfg *testServerConfig) {
			cfg.Recordings = &mockRecordingStore{getByIDFn: func(context.Context, string, bool, int) (*model.RecordingSession, error) {
				reads++
				return &model.RecordingSession{}, nil
			}}
		})
		response := httptest.NewRecorder()
		server.router.ServeHTTP(response, httptest.NewRequest("GET", "/api/v1/recordings/11111111-1111-1111-1111-111111111111?include_entries=true&max_body_bytes="+raw, nil))
		invalid := raw == "-1" || raw == "bad" || len(raw) > 20
		if invalid && (response.Code != 400 || reads != 0) || !invalid && (response.Code != 200 || reads != 1) {
			t.Fatal(raw, response.Code, reads, response.Body.String())
		}
	}
}
