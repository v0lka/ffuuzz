package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"ffuuzz/internal/metrics"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
)

type corpusCountFunc func(context.Context) (int64, error)

func (f corpusCountFunc) Count(ctx context.Context) (int64, error) { return f(ctx) }

// REST and MCP's common import service must observe the same storage-backed gauge.
func TestCorpusMetricsObserveRetainedDeleteAndBothImportPaths(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var count atomic.Int64
		count.Store(1)
		store := &mockRecordingStore{
			deleteFn: func(context.Context, string) (bool, error) { count.Add(-1); return true, nil },
			upsertFn: func(context.Context, model.RecordingSession) (bool, error) { count.Add(1); return true, nil },
		}
		ops := operations.NewEphemeral(operations.Config{Recordings: store})
		t.Cleanup(func() { _ = ops.Close(context.Background()) })
		srv := newTestServer(t, func(cfg *testServerConfig) {
			cfg.Recordings, cfg.Operations = store, ops
			cfg.Metrics = metrics.RegistryWithCorpus(corpusCountFunc(func(context.Context) (int64, error) { return count.Load(), nil }))
		})
		check := func(want string) {
			t.Helper()
			w := httptest.NewRecorder()
			srv.router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
			if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "\nffuuzz_corpus_size "+want+"\n") {
				t.Fatal("incorrect stored corpus metric", w.Code, w.Body.String())
			}
		}
		check("1")
		w := httptest.NewRecorder()
		srv.router.ServeHTTP(w, httptest.NewRequest(http.MethodDelete, "/api/v1/recordings/22222222-2222-4222-8222-222222222222", nil))
		if w.Code != http.StatusNoContent {
			t.Fatal(w.Code)
		}
		time.Sleep(time.Second + time.Nanosecond)
		check("0")
		r := model.RecordingSession{ID: "22222222-2222-4222-8222-222222222222", SchemaVersion: 1, CreatedAt: time.Now(),
			Target:  model.TargetInfo{Scheme: "http", Host: "metrics.invalid", Port: 80, Path: "/"},
			Entries: []model.Exchange{{RequestID: "seed", StartedAt: time.Now(), Request: model.RequestData{Method: "GET", Path: "/"}, Response: model.ResponseData{Status: 200}}}}
		if result, err := ops.ImportPrepared(context.Background(), []model.RecordingSession{r}, operations.ImportResult{}); err != nil || result.Imported != 1 {
			t.Fatal("shared import failed", result, err)
		}
		time.Sleep(time.Second + time.Nanosecond)
		check("1")
		r.ID = "33333333-3333-4333-8333-333333333333"
		data, err := json.Marshal(importRequest{Sessions: []model.RecordingSession{r}})
		if err != nil {
			t.Fatal(err)
		}
		w = httptest.NewRecorder()
		srv.router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/recordings/import", strings.NewReader(string(data))))
		if w.Code != http.StatusCreated {
			t.Fatal("REST import failed", w.Code, w.Body.String())
		}
		time.Sleep(time.Second + time.Nanosecond)
		check("2")
	})
}

// Prometheus errors must not reveal database credentials or claim a zero count.
func TestCorpusMetricsFailureDoesNotDiscloseStorageError(t *testing.T) {
	srv := newTestServer(t, func(cfg *testServerConfig) {
		cfg.Metrics = metrics.RegistryWithCorpus(corpusCountFunc(func(context.Context) (int64, error) {
			return 0, errors.New("PRIVATE_STORAGE_CREDENTIALS")
		}))
	})
	w := httptest.NewRecorder()
	srv.router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "ffuuzz_corpus_collection_success 0") || !strings.Contains(w.Body.String(), "ffuuzz_cert_cache_hits") || strings.Contains(w.Body.String(), "PRIVATE_") || strings.Contains(w.Body.String(), "\nffuuzz_corpus_size 0\n") {
		t.Fatal("failed corpus read was hidden or disclosed", w.Code, w.Body.String())
	}
}
