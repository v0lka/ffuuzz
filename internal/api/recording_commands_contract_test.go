package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ffuuzz/internal/db"
	"ffuuzz/internal/model"
)

func TestRecordingDeletionContracts(t *testing.T) {
	const id = "11111111-1111-1111-1111-111111111111"
	for _, tt := range []struct {
		name, code string
		status     int
	}{
		{"in use", "IN_USE", 409}, {"delete error", "DELETE_FAILED", 500}, {"missing", "NOT_FOUND", 404}, {"success", "", 204},
	} {
		t.Run(tt.name, func(t *testing.T) {
			writes := 0
			srv := newTestServer(t, func(cfg *testServerConfig) {
				cfg.Recordings = &mockRecordingStore{
					deleteFn: func(context.Context, string) (bool, error) {
						writes++
						if tt.name == "in use" {
							return false, errors.Join(errors.New("private SQL"), model.ErrRecordingsInUse)
						}
						if tt.name == "delete error" {
							return false, errors.New("private SQL")
						}
						return tt.name != "missing", nil
					},
				}
			})
			w := httptest.NewRecorder()
			srv.router.ServeHTTP(w, httptest.NewRequest("DELETE", "/api/v1/recordings/"+id, nil))
			if w.Code != tt.status || tt.code != "" && !strings.Contains(w.Body.String(), tt.code) || strings.Contains(w.Body.String(), "private SQL") {
				t.Fatalf("%d %s", w.Code, w.Body.String())
			}
			if writes != 1 {
				t.Fatal("deletion must be checked atomically in storage", writes)
			}
			if tt.status == 204 && w.Body.Len() != 0 {
				t.Fatal("successful deletion gained a body")
			}
		})
	}
	t.Run("prefix conflict", func(t *testing.T) {
		srv := newTestServer(t, func(cfg *testServerConfig) {
			cfg.Recordings = &mockRecordingStore{deleteByPrefixFn: func(context.Context, string, string, int, string) (int64, error) {
				return 0, errors.Join(errors.New("private SQL"), db.ErrRecordingsInUse)
			}}
		})
		w := httptest.NewRecorder()
		srv.router.ServeHTTP(w, httptest.NewRequest("DELETE", "/api/v1/recordings/by-prefix?scheme=http&host=example.test&port=80", nil))
		if w.Code != 409 || !strings.Contains(w.Body.String(), "IN_USE") || strings.Contains(w.Body.String(), "private SQL") {
			t.Fatal(w.Code, w.Body.String())
		}
	})
}

func TestRecordingPrefixValidationPrecedence(t *testing.T) {
	for _, tt := range []struct{ scheme, host, port, code, message string }{
		{"", "", "bad", "MISSING_PARAMS", "scheme, host, and port are required"},
		{"file", strings.Repeat("x", 254), "bad", "INVALID_SCHEME", "scheme must be http or https"},
		{"http", strings.Repeat("x", 254), "bad", "INVALID_HOST", "host must not exceed 253 characters"},
		{"http", "::1", "bad", "INVALID_PORT", "port must be an integer"},
		{"http", "::1", "0", "INVALID_PORT", "port must be between 1 and 65535"},
	} {
		srv := newTestServer(t, func(cfg *testServerConfig) {
			cfg.Recordings = &mockRecordingStore{deleteByPrefixFn: func(context.Context, string, string, int, string) (int64, error) {
				t.Fatal("invalid deletion reached storage")
				return 0, nil
			}}
		})
		q := url.Values{"scheme": {tt.scheme}, "host": {tt.host}, "port": {tt.port}, "path_prefix": {strings.Repeat("x", 2049)}}
		w := httptest.NewRecorder()
		srv.router.ServeHTTP(w, httptest.NewRequest("DELETE", "/api/v1/recordings/by-prefix?"+q.Encode(), nil))
		var body errorView
		if json.Unmarshal(w.Body.Bytes(), &body) != nil || w.Code != 400 || body.Error != tt.code || body.Message != tt.message {
			t.Fatal(w.Code, w.Body.String())
		}
	}
}

func TestCURLSelectionKeepsResourceValidationPrecedence(t *testing.T) {
	const id = "11111111-1111-1111-1111-111111111111"
	for _, tt := range []struct {
		name    string
		session *model.RecordingSession
		status  int
		code    string
	}{
		{"missing", nil, 404, "NOT_FOUND"},
		{"invalid target", &model.RecordingSession{}, 422, "CURL_UNSUPPORTED"},
		{"invalid selector", &model.RecordingSession{Target: model.TargetInfo{Scheme: "http", Host: "::1", Port: 80}}, 400, "INVALID_SELECTOR"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			srv := newTestServer(t, func(cfg *testServerConfig) {
				cfg.Recordings = &mockRecordingStore{getByIDFn: func(context.Context, string, bool, int) (*model.RecordingSession, error) { return tt.session, nil }}
			})
			w := httptest.NewRecorder()
			srv.router.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/recordings/"+id+"/curl?exchange_index=bad", nil))
			if w.Code != tt.status || !strings.Contains(w.Body.String(), tt.code) {
				t.Fatal(w.Code, w.Body.String())
			}
		})
	}
}

func TestArtifactDownloadRetainsCompleteOriginalJSON(t *testing.T) {
	const id = "11111111-1111-1111-1111-111111111111"
	data := []byte("{\n  \"legacy_private_extension\": \"kept\", \"session\": {\"entries\":[]}\n}\n")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "raw.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	srv := newTestServer(t, func(cfg *testServerConfig) {
		cfg.ArtifactDir = dir
		cfg.Artifacts = &mockArtifactStore{getByFindingIDFn: func(context.Context, string) (*model.Artifact, error) {
			return &model.Artifact{FilePath: "raw.json"}, nil
		}}
	})
	w := httptest.NewRecorder()
	srv.router.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/findings/"+id+"/artifact", nil))
	if w.Code != 200 || w.Body.String() != string(data) {
		t.Fatal(w.Code, w.Body.String())
	}
}

func TestCURLExplicitEmptyIndexKeepsItsError(t *testing.T) {
	const id = "11111111-1111-1111-1111-111111111111"
	srv := newTestServer(t, func(cfg *testServerConfig) {
		cfg.Recordings = &mockRecordingStore{getByIDFn: func(context.Context, string, bool, int) (*model.RecordingSession, error) {
			return &model.RecordingSession{Target: model.TargetInfo{Scheme: "http", Host: "example.test", Port: 80}, Entries: []model.Exchange{{RequestID: "probe", Request: model.RequestData{Method: "GET", Path: "/probe"}}}}, nil
		}}
	})
	for _, query := range []string{"exchange_index=", "exchange_index=&request_id=probe", "exchange_index=&exchange_index=0"} {
		w := httptest.NewRecorder()
		srv.router.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/recordings/"+id+"/curl?"+query, nil))
		if w.Code != 400 || !strings.Contains(w.Body.String(), "INVALID_SELECTOR") {
			t.Fatal(query, w.Code, w.Body.String())
		}
	}
}
