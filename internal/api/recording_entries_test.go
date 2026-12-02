package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
)

// Strict bounds fail before storage; the legacy endpoint never loads all entries.
func TestRecordingEntryPagingAndLegacyReadLimits(t *testing.T) {
	const id = "11111111-1111-1111-1111-111111111111"
	reads := 0
	exists := true
	server := newTestServer(t, func(cfg *testServerConfig) {
		cfg.Recordings = &mockRecordingStore{
			getByIDFn: func(_ context.Context, _ string, entries bool, _ int) (*model.RecordingSession, error) {
				reads++
				if entries {
					t.Error("unbounded entry read")
				}
				if !exists {
					return nil, nil
				}
				return &model.RecordingSession{ID: id, EntryCount: 100}, nil
			},
			readEntriesFn: func(_ context.Context, _ string, limit, offset, maxBody int) ([]model.Exchange, bool, error) {
				reads++
				entries := make([]model.Exchange, limit)
				if offset >= 100 {
					return []model.Exchange{}, false, nil
				}
				return entries, offset+limit < 100, nil
			},
		}
	})
	for _, query := range []string{"limit=0", "limit=51", "limit=bad", "limit=", "offset=-1", "offset=1000001", "offset=bad", "max_body_bytes=0", "max_body_bytes=-1", "max_body_bytes=65537", "max_body_bytes=bad"} {
		w := httptest.NewRecorder()
		server.router.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/recordings/"+id+"/entries?"+query, nil))
		if w.Code != 400 || reads != 0 {
			t.Fatal(query, w.Code, reads, w.Body.String())
		}
	}
	for _, offset := range []string{"0", "20", "100"} {
		w := httptest.NewRecorder()
		server.router.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/recordings/"+id+"/entries?offset="+offset, nil))
		var page operations.RecordingEntryPage
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &page) != nil || page.RecordingID != id || page.Items == nil || page.MaxBodyBytes != 65536 {
			t.Fatal(w.Code, w.Body.String())
		}
		if offset == "100" {
			if page.NextOffset != nil || len(page.Items) != 0 {
				t.Fatal(page)
			}
		} else if page.NextOffset == nil || *page.NextOffset != page.Offset+20 {
			t.Fatal(page)
		}
	}
	w := httptest.NewRecorder()
	server.router.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/recordings/"+id+"?include_entries=true", nil))
	if w.Code != 413 {
		t.Fatal("large recording returned as full detail", w.Code, w.Body.String())
	}
	exists = false
	w = httptest.NewRecorder()
	server.router.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/recordings/"+id+"/entries", nil))
	if w.Code != 404 {
		t.Fatal(w.Code, w.Body.String())
	}
}
