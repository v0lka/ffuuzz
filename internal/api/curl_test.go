package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ffuuzz/internal/artifactio"
	"ffuuzz/internal/model"
)

func TestRecordingCURLRequiresExplicitExchangeAndFullBody(t *testing.T) {
	id := "11111111-1111-1111-1111-111111111111"
	sess := model.RecordingSession{Target: model.TargetInfo{Scheme: "https", Host: "example.test", Port: 443}, Entries: []model.Exchange{{RequestID: "login", Request: model.RequestData{Method: "POST", Path: "/login"}}, {RequestID: "probe", Request: model.RequestData{Method: "GET", Path: "/probe"}}}}
	s := newTestServer(t, func(cfg *testServerConfig) {
		cfg.Recordings = &mockRecordingStore{getByIDFn: func(_ context.Context, _ string, entries bool, maxBytes int) (*model.RecordingSession, error) {
			if maxBytes != 0 {
				t.Fatal("export loaded partial request")
			}
			return &sess, nil
		}}
	})
	for _, tc := range []struct {
		query  string
		status int
	}{{"", 400}, {"?request_id=missing", 404}, {"?request_id=probe", 200}, {"?exchange_index=1", 200}, {"?exchange_index=-1", 400}, {"?request_id=probe&exchange_index=1", 400}} {
		w := httptest.NewRecorder()
		s.router.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/recordings/"+id+"/curl"+tc.query, nil))
		if w.Code != tc.status {
			t.Fatalf("%s: %d %s", tc.query, w.Code, w.Body.String())
		}
		if w.Code == 200 && (!strings.Contains(w.Body.String(), "/probe") || w.Header().Get("Cache-Control") != "no-store") {
			t.Fatal(w.Body.String())
		}
	}
}

func TestFindingCURLUsesArtifactTargetAndMatchedExchange(t *testing.T) {
	dir := t.TempDir()
	index := 1
	payload := model.ArtifactPayload{Target: model.TargetURL{BaseURL: "https://actual-target.test"}, MatchedExchangeIndex: &index, Session: model.RecordingSession{Target: model.TargetInfo{Scheme: "https", Host: "old.test", Port: 443}, Entries: []model.Exchange{{RequestID: "login", Request: model.RequestData{Method: "GET", Path: "/login"}}, {RequestID: "mutated", Request: model.RequestData{Method: "POST", Path: "/changed"}}}}}
	data, _ := json.Marshal(payload)
	if err := os.WriteFile(filepath.Join(dir, "artifact.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	s := newTestServer(t, func(cfg *testServerConfig) {
		cfg.ArtifactDir = dir
		cfg.Artifacts = &mockArtifactStore{getByFindingIDFn: func(context.Context, string) (*model.Artifact, error) {
			return &model.Artifact{FilePath: "artifact.json"}, nil
		}}
	})
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/findings/11111111-1111-1111-1111-111111111111/curl", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "actual-target.test/changed") || strings.Contains(w.Body.String(), "old.test") {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	payload.Session.Entries[1].Request.HTTP1Framing = "cl_conflict"
	data, _ = json.Marshal(payload)
	_ = os.WriteFile(filepath.Join(dir, "artifact.json"), data, 0600)
	w = httptest.NewRecorder()
	s.router.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/findings/11111111-1111-1111-1111-111111111111/curl", nil))
	if w.Code != 422 || !strings.Contains(w.Body.String(), "CURL_UNSUPPORTED") {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}

// Every cURL read must enforce the same evidence boundary as the detail view.
func TestFindingCURLRejectsUnavailableOrUntrustedArtifact(t *testing.T) {
	const id = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	for _, name := range []string{"pending", "failed", "unknown state", "digest", "size", "traversal", "absolute path", "escaping symlink", "directory", "oversized", "invalid JSON", "row identity", "payload identity", "canceled"} {
		t.Run(name, func(t *testing.T) {
			// Start with a valid, published artifact so each case isolates one failure.
			dir := t.TempDir()
			payload := model.ArtifactPayload{FindingID: id, Target: model.TargetURL{BaseURL: "https://private-target.test"}, Session: model.RecordingSession{Entries: []model.Exchange{{Request: model.RequestData{Method: "GET", Path: "/private-path"}}}}}
			data, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "artifact.json")
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			a := model.Artifact{FindingID: id, FilePath: "artifact.json", State: "READY", SizeBytes: int64(len(data)), SHA256: artifactio.Digest(data)}
			status, code := http.StatusUnprocessableEntity, "ARTIFACT_UNAVAILABLE"
			switch name {
			case "pending":
				a.State = "PENDING"
			case "failed":
				a.State = "FAILED"
			case "unknown state":
				a.State = "UNKNOWN"
			case "digest":
				a.SHA256 = strings.Repeat("0", 64)
			case "size":
				a.SizeBytes++
			case "traversal":
				a.FilePath = "../private-artifact.json"
				status, code = http.StatusBadRequest, "INVALID_PATH"
			case "absolute path":
				a.FilePath = path
				status, code = http.StatusBadRequest, "INVALID_PATH"
			case "escaping symlink":
				outside := filepath.Join(t.TempDir(), "private-artifact.json")
				if err := os.WriteFile(outside, data, 0600); err != nil {
					t.Fatal(err)
				}
				a.FilePath = "link.json"
				if err := os.Symlink(outside, filepath.Join(dir, a.FilePath)); err != nil {
					t.Skipf("symlinks unavailable: %v", err)
				}
			case "directory":
				a.FilePath = "subdir"
				if err := os.Mkdir(filepath.Join(dir, a.FilePath), 0700); err != nil {
					t.Fatal(err)
				}
			case "oversized":
				if err := os.Truncate(path, artifactio.MaxBytes+1); err != nil {
					t.Fatal(err)
				}
			case "invalid JSON":
				if err := os.WriteFile(path, []byte("private malformed artifact"), 0600); err != nil {
					t.Fatal(err)
				}
				a.SizeBytes, a.SHA256 = 0, ""
				code = "INVALID_ARTIFACT"
			case "row identity":
				a.FindingID = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
				code = "INVALID_ARTIFACT"
			case "payload identity":
				a.FindingID = ""
				payload.FindingID = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
				data, err = json.Marshal(payload)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
				a.SizeBytes, a.SHA256 = int64(len(data)), artifactio.Digest(data)
				code = "INVALID_ARTIFACT"
			case "canceled":
				status, code = 499, "CANCELED"
			}
			s := newTestServer(t, func(cfg *testServerConfig) {
				cfg.ArtifactDir = dir
				cfg.Artifacts = &mockArtifactStore{getByFindingIDFn: func(context.Context, string) (*model.Artifact, error) { return &a, nil }}
			})
			t.Cleanup(func() { _ = s.Shutdown(context.Background()) })
			request := httptest.NewRequest("GET", "/api/v1/findings/"+id+"/curl", nil)
			if name == "canceled" {
				ctx, cancel := context.WithCancel(request.Context())
				cancel()
				request = request.WithContext(ctx)
			}
			w := httptest.NewRecorder()
			s.router.ServeHTTP(w, request)
			var response errorView
			if w.Code != status || json.Unmarshal(w.Body.Bytes(), &response) != nil || response.Error != code {
				t.Fatalf("got %d %s; want %d %s", w.Code, w.Body.String(), status, code)
			}
			// Public failures disclose neither local paths nor the captured request.
			for _, private := range []string{dir, "private-target", "private-path", "private malformed"} {
				if strings.Contains(w.Body.String(), private) {
					t.Fatalf("private evidence leaked: %s", w.Body.String())
				}
			}
			if w.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("artifact export error may be cached")
			}
		})
	}
}

// Preserve legacy evidence and accept all UUID spellings supported by the API.
func TestFindingCURLSupportsLegacyAndVerifiedArtifact(t *testing.T) {
	const id = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	for _, legacy := range []bool{false, true} {
		dir := t.TempDir()
		payload := model.ArtifactPayload{Target: model.TargetURL{BaseURL: "https://target.test"}, Session: model.RecordingSession{Entries: []model.Exchange{{Request: model.RequestData{Method: "GET", Path: "/probe"}}}}}
		if !legacy {
			payload.FindingID = id
		}
		data, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "artifact.json"), data, 0600); err != nil {
			t.Fatal(err)
		}
		a := model.Artifact{FilePath: "artifact.json"}
		if !legacy {
			a.FindingID, a.State, a.SizeBytes, a.SHA256 = id, "READY", int64(len(data)), artifactio.Digest(data)
		}
		s := newTestServer(t, func(cfg *testServerConfig) {
			cfg.ArtifactDir = dir
			cfg.Artifacts = &mockArtifactStore{getByFindingIDFn: func(_ context.Context, selected string) (*model.Artifact, error) {
				if selected != id {
					t.Fatalf("noncanonical lookup: %s", selected)
				}
				return &a, nil
			}}
		})
		t.Cleanup(func() { _ = s.Shutdown(context.Background()) })
		w := httptest.NewRecorder()
		s.router.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/findings/"+strings.ToUpper(id)+"/curl", nil))
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "target.test/probe") {
			t.Fatalf("legacy=%v: %d %s", legacy, w.Code, w.Body.String())
		}
	}
}
