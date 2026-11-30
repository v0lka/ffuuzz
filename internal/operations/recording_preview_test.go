package operations

import (
	"context"
	"encoding/json"
	"ffuuzz/internal/model"
	"strings"
	"testing"
)

type previewOnlyStore struct {
	RecordingStore
	called bool
}

func (s *previewOnlyStore) Preview(_ context.Context, id string, limit int) (*model.RecordingSession, error) {
	if limit != 8 {
		panic("preview is not bounded")
	}
	s.called = true
	return &model.RecordingSession{ID: id, Target: model.TargetInfo{Path: "/reset/PRIVATE_PATH_TOKEN"}, Entries: []model.Exchange{{
		Request: model.RequestData{Method: "GET", Path: "/users/PRIVATE_PATH_EMAIL", BodyB64: "c2VjcmV0"},
	}}}, nil
}

// Model-facing reads must never fall back to loading a complete recording.
func TestRecordingPreviewUsesBoundedPortAndRedactsPaths(t *testing.T) {
	store := &previewOnlyStore{}
	service := NewEphemeral(Config{Recordings: store})
	defer func() { _ = service.Close(context.Background()) }()
	r, err := service.Recording(context.Background(), "11111111-1111-1111-1111-111111111111")
	if err != nil || !store.called {
		t.Fatal(r, err)
	}
	data, _ := json.Marshal(r)
	if strings.Contains(string(data), "PRIVATE_PATH_") || strings.Contains(string(data), "c2VjcmV0") {
		t.Fatal("private evidence escaped preview", string(data))
	}
	if _, err := service.RecordingDetail(context.Background(), "not-a-uuid", true, 0); PublicError(err).Code != "INVALID_ID" {
		t.Fatal(err)
	}
}

// URL and standalone paths share a structural policy across reports and MCP.
func TestPathRedactionOmitsLiteralSegmentsEverywhere(t *testing.T) {
	data, err := SanitizeJSON(map[string]any{"url": "https://user:pass@example.test/reset/PRIVATE_PATH_TOKEN?q=secret#private", "path": "/invite/PRIVATE_PATH_TOKEN", "endpoint": "/users/PRIVATE_PATH_EMAIL", "segment": "PRIVATE_PATH_TOKEN", "redirect_location": "https:PRIVATE_PATH_TOKEN"})
	if err != nil || strings.Contains(string(data), "PRIVATE_PATH_") || strings.Contains(string(data), "pass") || strings.Contains(string(data), "secret") {
		t.Fatal(string(data), err)
	}
}
