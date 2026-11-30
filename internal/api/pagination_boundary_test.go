package api

import (
	"context"
	"encoding/json"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"net/http/httptest"
	"testing"
)

type offsetCapRecordingStore struct{ *mockRecordingStore }

func (*offsetCapRecordingStore) GetTreePage(_ context.Context, limit, offset int) ([]model.TreeEntry, error) {
	return []model.TreeEntry{{Scheme: "https", Host: "example.invalid", Port: 443, Path: "/a", Count: 1}, {Scheme: "https", Host: "example.invalid", Port: 443, Path: "/b", Count: 1}}, nil
}

// REST retains explicit incompleteness after the final permitted starting offset.
func TestRecordingTreePageAtOffsetCapIsExplicitlyPartial(t *testing.T) {
	server := newTestServer(t, func(cfg *testServerConfig) {
		cfg.Recordings = &offsetCapRecordingStore{mockRecordingStore: &mockRecordingStore{}}
	})
	defer func() { _ = server.Shutdown(context.Background()) }()
	response := httptest.NewRecorder()
	server.router.ServeHTTP(response, httptest.NewRequest("GET", "/api/v1/recordings/tree/page?limit=1&offset=1000000", nil))
	var page operations.RecordingTreePage
	if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &page) != nil || !page.Partial || page.NextOffset != nil || len(page.Items) != 1 {
		t.Fatal("REST tree lost cap incompleteness", response.Code, response.Body.String())
	}
}
