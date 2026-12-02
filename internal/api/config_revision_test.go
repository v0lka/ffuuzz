package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"ffuuzz/internal/config"
)

func TestConfigStaleRevisionCannotOverwriteSavedFile(t *testing.T) {
	srv, cleanup := newTestServerWithEnv(t, "FFUUZZ_LLM_API_KEY=PRIVATE_FIXTURE_KEY\nFFUUZZ_WORKERS=8\n")
	defer cleanup()
	read := func() configResponse {
		t.Helper()
		response := httptest.NewRecorder()
		srv.router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/config", nil))
		var view configResponse
		if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(response.Body.Bytes(), &view) != nil || view.Revision == "" {
			t.Fatal("configuration snapshot unavailable")
		}
		if strings.Contains(response.Body.String(), "PRIVATE_FIXTURE_KEY") {
			t.Fatal("configuration snapshot exposed masked key")
		}
		return view
	}
	save := func(revision string, patch map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		patch["expected_revision"] = revision
		body, err := json.Marshal(patch)
		if err != nil {
			t.Fatal(err)
		}
		response := httptest.NewRecorder()
		srv.router.ServeHTTP(response, httptest.NewRequest(http.MethodPut, "/api/v1/config", strings.NewReader(string(body))))
		return response
	}
	initial := read()
	if response := save(initial.Revision, map[string]any{"workers": 17}); response.Code != http.StatusOK {
		t.Fatalf("first save: %d", response.Code)
	}
	stale := save(initial.Revision, map[string]any{"workers": 8, "rps": 71})
	if stale.Code != http.StatusConflict || !strings.Contains(stale.Body.String(), `"error":"CONFIG_CHANGED"`) || strings.Contains(stale.Body.String(), "PRIVATE_FIXTURE_KEY") || strings.Contains(stale.Body.String(), srv.envPath) {
		t.Fatalf("stale edit must return a safe conflict: %d", stale.Code)
	}
	current := read()
	if current.Workers != 17 || current.RPS != initial.RPS || current.Revision == initial.Revision {
		t.Fatal("stale request changed settings")
	}
	if response := save(current.Revision, map[string]any{"rps": 71}); response.Code != http.StatusOK {
		t.Fatalf("next save: %d", response.Code)
	}
	if final := read(); final.Workers != 17 || final.RPS != 71 {
		t.Fatal("fresh partial edit changed unrelated settings")
	}
}

func TestConfigUnchangedReferenceKeepsStartupMeaning(t *testing.T) {
	t.Setenv("FFUUZZ_TEST_SAVED_ROOT", "/fixture/root")
	srv, cleanup := newTestServerWithEnv(t, "FFUUZZ_ARTIFACT_DIR=${FFUUZZ_TEST_SAVED_ROOT}/artifacts\n")
	defer cleanup()
	response := httptest.NewRecorder()
	srv.router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/config", nil))
	var view configResponse
	if err := json.Unmarshal(response.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(map[string]any{"artifact_dir": view.ArtifactDir, "workers": 19, "expected_revision": view.Revision})
	if err != nil {
		t.Fatal(err)
	}
	response = httptest.NewRecorder()
	srv.router.ServeHTTP(response, httptest.NewRequest(http.MethodPut, "/api/v1/config", strings.NewReader(string(body))))
	if response.Code != http.StatusOK {
		t.Fatalf("save: %d", response.Code)
	}
	data, err := os.ReadFile(srv.envPath)
	if err != nil {
		t.Fatal(err)
	}
	values, err := config.ParseDotEnv(data, os.LookupEnv)
	if err != nil || values["FFUUZZ_ARTIFACT_DIR"] != "/fixture/root/artifacts" || values["FFUUZZ_WORKERS"] != "19" {
		t.Fatal("unrelated save changed startup expansion", err)
	}
}
