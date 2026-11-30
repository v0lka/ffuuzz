package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"ffuuzz/internal/replayer"
	"github.com/rs/zerolog"
)

func TestImportRecordingSelectionLimitBeforeWrites(t *testing.T) {
	for _, count := range []int{10000, 10001} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			sessions := make([]model.RecordingSession, count)
			for i := range sessions {
				sessions[i].ID = uuid.NewString()
			}
			data, err := json.Marshal(importRequest{Sessions: sessions})
			if err != nil {
				t.Fatal(err)
			}
			writes := 0
			srv := newTestServer(t, func(cfg *testServerConfig) {
				cfg.Recordings = &mockRecordingStore{upsertFn: func(context.Context, model.RecordingSession) (bool, error) { writes++; return true, nil }}
			})
			w := httptest.NewRecorder()
			srv.router.ServeHTTP(w, httptest.NewRequest("POST", "/api/v1/recordings/import", bytes.NewReader(data)))
			wantStatus, wantWrites := 201, 10000
			if count > 10000 {
				wantStatus, wantWrites = 413, 0
			}
			if w.Code != wantStatus || writes != wantWrites {
				t.Fatalf("status=%d writes=%d body=%.200s", w.Code, writes, w.Body.String())
			}
			if count > 10000 && !strings.Contains(w.Body.String(), "IMPORT_LIMIT") {
				t.Fatal(w.Body.String())
			}
		})
	}
}

func TestImportedRequestCannotReplaceReplayTarget(t *testing.T) {
	var calls atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer target.Close()
	foreign := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer foreign.Close()
	foreignURL, _ := url.Parse(foreign.URL)
	var saved model.RecordingSession
	srv := newTestServer(t, func(cfg *testServerConfig) {
		cfg.Recordings = &mockRecordingStore{upsertFn: func(_ context.Context, s model.RecordingSession) (bool, error) { saved = s; return true, nil }}
	})
	data, _ := json.Marshal(importRequest{Sessions: []model.RecordingSession{{
		ID: uuid.NewString(), Entries: []model.Exchange{{Request: model.RequestData{Method: "POST", Path: "@" + foreignURL.Host + "/collect", BodyB64: "c2VjcmV0", Headers: map[string][]string{"Authorization": {"secret"}}}}},
	}}})
	w := httptest.NewRecorder()
	srv.router.ServeHTTP(w, httptest.NewRequest("POST", "/api/v1/recordings/import", bytes.NewReader(data)))
	if w.Code != 201 || len(saved.Entries) != 1 {
		t.Fatal(w.Code, w.Body.String())
	}
	result := replayer.New(nil, zerolog.Nop()).ReplayExchange(context.Background(), saved.Entries[0], target.URL, nil)
	if !errors.Is(result.Err, replayer.ErrTargetScope) || calls.Load() != 0 {
		t.Fatalf("result=%+v calls=%d", result, calls.Load())
	}
}

type exportWalkStore struct {
	mockRecordingStore
	walk func(context.Context, string, string, func(model.RecordingSession, *model.Exchange) error) error
}

func (s *exportWalkStore) WalkExport(ctx context.Context, filter model.RecordingFilter, visit func(model.RecordingSession, *model.Exchange) error) error {
	host, path := filter.Host, filter.PathPrefix
	return s.walk(ctx, host, path, visit)
}

func TestExportPreservesSessionsAndExchanges(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	ex := model.Exchange{RequestID: "request", StartedAt: now, DurationMs: 41,
		Request: model.RequestData{Method: "POST", Path: "/a%2Fb", Query: "a=1&a=2", Headers: map[string][]string{"X-Test": {"one", "two"}}, BodyB64: strings.Repeat("YWJj", 100000), BodyTruncated: true,
			SchemaHints: []model.ParameterHint{{Name: "id", Location: "path", Type: "integer"}}},
		Response: model.ResponseData{Status: 202, BodyB64: "0J/RgNC40LLQtdGC", BodyTruncated: true, Headers: map[string][]string{"Content-Type": {"text/plain"}}},
	}
	sessions := []model.RecordingSession{
		{ID: "populated", SchemaVersion: 1, CreatedAt: now, Target: model.TargetInfo{Scheme: "https", Host: "example.com", Port: 443, Path: "/a"}, EntryCount: 2, Entries: []model.Exchange{ex, ex}},
		{ID: "empty", SchemaVersion: 1, CreatedAt: now},
	}
	srv := newTestServer(t, func(cfg *testServerConfig) {
		cfg.Recordings = &mockRecordingStore{listAllFn: func(context.Context, string, string) ([]model.RecordingSession, error) { return sessions, nil }}
	})
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	w := httptest.NewRecorder()
	srv.router.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/recordings/export", nil))
	var got exportResponse
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil || !reflect.DeepEqual(got.Sessions, sessions) {
		t.Fatalf("export status=%d sessions=%d length=%d", w.Code, len(got.Sessions), w.Body.Len())
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 0 {
		t.Fatal("export temporary file retained", files, err)
	}
}

func TestExportFailureDoesNotPublishPartialDownload(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	store := &exportWalkStore{walk: func(_ context.Context, host, path string, visit func(model.RecordingSession, *model.Exchange) error) error {
		if host != "example.com" || path != `/a_%\` {
			t.Fatalf("filters=%q %q", host, path)
		}
		files, _ := filepath.Glob(filepath.Join(dir, "ffuuzz-*"))
		if len(files) != 0 {
			t.Fatal("private export retained a visible pathname", files)
		}
		if err := visit(model.RecordingSession{ID: "one"}, &model.Exchange{Request: model.RequestData{BodyB64: "private-body"}}); err != nil {
			return err
		}
		return errors.New("private database error")
	}}
	srv := newTestServer(t, func(cfg *testServerConfig) { cfg.Recordings = store })
	w := httptest.NewRecorder()
	srv.router.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/recordings/export?"+url.Values{"host": {"example.com"}, "path_prefix": {"/a_%\\"}}.Encode(), nil))
	if w.Code != 500 || w.Header().Get("Content-Disposition") != "" || strings.Contains(w.Body.String(), "private") {
		t.Fatal(w.Code, w.Header(), w.Body.String())
	}
	files, _ := os.ReadDir(dir)
	if len(files) != 0 {
		t.Fatal("temporary export leaked", files)
	}
}

type countExportWriter struct {
	bytes  int64
	failAt int64
}

var errExportWrite = errors.New("export destination failed")

func (w *countExportWriter) Write(p []byte) (int, error) {
	if w.failAt > 0 && w.bytes+int64(len(p)) > w.failAt {
		return 0, errExportWrite
	}
	w.bytes += int64(len(p))
	return len(p), nil
}
func TestExportWritesIncrementallyAndStopsOnWriterFailure(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprint(fail), func(t *testing.T) {
			out := &countExportWriter{}
			if fail {
				out.failAt = 200000
			}
			visits := 0
			store := &exportWalkStore{walk: func(ctx context.Context, _, _ string, visit func(model.RecordingSession, *model.Exchange) error) error {
				ex := model.Exchange{Request: model.RequestData{BodyB64: strings.Repeat("YWJj", 1<<15)}}
				for i := 0; i < 1000; i++ {
					previous := out.bytes
					visits++
					if err := visit(model.RecordingSession{ID: "large"}, &ex); err != nil {
						return err
					}
					if out.bytes <= previous {
						t.Fatal("export buffered entire recording")
					}
				}
				return nil
			}}
			srv := newTestServer(t, func(cfg *testServerConfig) { cfg.Recordings = store })
			err := srv.recordingOps.WriteRecordingsExport(context.Background(), out, operations.RecordingFilterInput{})
			if fail {
				if !errors.Is(err, errExportWrite) || visits != 2 {
					t.Fatal(err, visits)
				}
			} else if err != nil || out.bytes < 120<<20 || visits != 1000 {
				t.Fatal(err, out.bytes, visits)
			}
		})
	}
}

func TestExportStopsOnCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	visits := 0
	store := &exportWalkStore{walk: func(ctx context.Context, _, _ string, visit func(model.RecordingSession, *model.Exchange) error) error {
		for i := 0; i < 10; i++ {
			visits++
			if err := visit(model.RecordingSession{ID: uuid.NewString()}, nil); err != nil {
				return err
			}
		}
		return nil
	}}
	srv := newTestServer(t, func(cfg *testServerConfig) { cfg.Recordings = store })
	if err := srv.recordingOps.WriteRecordingsExport(ctx, io.Discard, operations.RecordingFilterInput{}); !errors.Is(err, context.Canceled) || visits != 1 {
		t.Fatal(err, visits)
	}
}
