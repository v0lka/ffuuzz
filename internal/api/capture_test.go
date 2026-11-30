package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ffuuzz/internal/model"
	"ffuuzz/internal/recorder"
	"github.com/rs/zerolog"
)

type captureInserter struct{ err error }

func (s captureInserter) FindOrAppend(context.Context, model.RecordingSession) (string, bool, error) {
	return "id", false, s.err
}

// The real recorder-to-API path returns only acknowledgement counts and safe enums.
func TestCaptureStatusShowsRecordingFailuresWithoutSecrets(t *testing.T) {
	rec := recorder.NewDBRecorder(captureInserter{err: errors.New("PRIVATE_DB_TOKEN")}, nil, zerolog.Nop())
	_ = rec.Record(&recorder.TxRecord{URL: "https://secret.test/?token=SECRET"})
	srv := newTestServer(t, func(cfg *testServerConfig) { cfg.Capture = rec; cfg.Addr = "127.0.0.1:0" })
	req := httptest.NewRequest("GET", "http://127.0.0.1/api/v1/recordings/capture-status", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	w := httptest.NewRecorder()
	srv.httpServer.Handler.ServeHTTP(w, req)
	var status model.CaptureStatus
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &status) != nil {
		t.Fatal(w.Code, w.Body.String())
	}
	if !status.Available || status.Failed != 1 || status.LastFailureReason != model.CaptureWriteError {
		t.Fatal(status)
	}
	for _, secret := range []string{"PRIVATE_", "SECRET", "secret.test"} {
		if strings.Contains(w.Body.String(), secret) {
			t.Fatal("public capture status leaked data")
		}
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("capture state cached")
	}
	// A third-party site cannot read even this aggregate local status.
	req.Header.Set("Origin", "https://untrusted.test")
	w = httptest.NewRecorder()
	srv.httpServer.Handler.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatal(w.Code)
	}
}

func TestCaptureStatusReportsUnavailableProvider(t *testing.T) {
	srv := newTestServer(t)
	w := httptest.NewRecorder()
	srv.router.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/recordings/capture-status", nil))
	var status model.CaptureStatus
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &status) != nil || status.Available {
		t.Fatal(w.Code, w.Body.String())
	}
}
