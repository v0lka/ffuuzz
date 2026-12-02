package api

import (
	"context"
	"ffuuzz/internal/model"
	"net/http/httptest"
	"testing"
)

type originRecordingStore struct {
	mockRecordingStore
	list, export model.RecordingFilter
}

func (s *originRecordingStore) List(_ context.Context, _, _ int, f model.RecordingFilter) ([]model.RecordingSession, error) {
	s.list = f
	return nil, nil
}
func (s *originRecordingStore) WalkExport(_ context.Context, f model.RecordingFilter, _ func(model.RecordingSession, *model.Exchange) error) error {
	s.export = f
	return nil
}

func TestRecordingOriginSelectorsReachListAndExport(t *testing.T) {
	store := &originRecordingStore{}
	s := newTestServer(t, func(cfg *testServerConfig) { cfg.Recordings = store })
	defer func() { _ = s.Shutdown(context.Background()) }()
	for _, path := range []string{"/api/v1/recordings", "/api/v1/recordings/export"} {
		w := httptest.NewRecorder()
		s.router.ServeHTTP(w, httptest.NewRequest("GET", path+"?host=example.test&scheme=https&port=8443&path_prefix=%2Fa_%25", nil))
		if w.Code < 200 || w.Code >= 300 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	want := model.RecordingFilter{Scheme: "https", Host: "example.test", Port: 8443, PathPrefix: `/a_%`}
	if store.list != want || store.export != want {
		t.Fatal(store.list, store.export)
	}
	for _, query := range []string{"scheme=ftp", "port=0", "port=-1", "port=65536", "port=no"} {
		for _, path := range []string{"/api/v1/recordings", "/api/v1/recordings/export"} {
			w := httptest.NewRecorder()
			s.router.ServeHTTP(w, httptest.NewRequest("GET", path+"?"+query, nil))
			if w.Code != 400 {
				t.Fatal(query, w.Code, w.Body.String())
			}
		}
	}
}
