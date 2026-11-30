package cli

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ffuuzz/internal/settings"
)

// Verify stale edits and startup semantics through the shipped HTTP server.
func TestLiveBuiltProductSavedSettings(t *testing.T) {
	dsn, binary := os.Getenv("FFUUZZ_PRODUCT_TEST_DSN"), os.Getenv("FFUUZZ_SMOKE_BINARY")
	if dsn == "" || binary == "" {
		if os.Getenv("FFUUZZ_REQUIRE_PRODUCT_TESTS") == "1" {
			t.Fatal("product acceptance configuration required")
		}
		t.Skip("dedicated PostgreSQL and an explicitly built FFUUZZ binary required")
	}
	if err := validateProductTestDSN(dsn); err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(binary) {
		t.Fatal("FFUUZZ_SMOKE_BINARY must be absolute")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, ".env")
	const reference = "FFUUZZ_ARTIFACT_DIR=${FFUUZZ_ACCEPTANCE_ROOT}/artifacts\n"
	const secret = "SAVED_SETTINGS_FIXTURE_KEY"
	initial := reference + "FFUUZZ_REQ_TIMEOUT=1m30s\nFFUUZZ_LLM_API_KEY=" + secret + "\n"
	if err := os.WriteFile(path, []byte(initial), 0600); err != nil {
		t.Fatal(err)
	}
	p := startProduct(t, binary, dsn, dir, "FFUUZZ_ACCEPTANCE_ROOT="+dir)
	var before settings.View
	r := p.mustRequest(t, http.MethodGet, "/api/v1/config", nil, http.StatusOK, &before)
	if before.Revision == "" || before.ReqTimeout != "1m30s" || bytes.Contains(r.body, []byte(secret)) || r.header.Get("Cache-Control") != "no-store" {
		t.Fatal("saved snapshot or secret policy is invalid")
	}
	var active settings.RuntimeView
	p.mustRequest(t, http.MethodGet, "/api/v1/config/runtime", nil, http.StatusOK, &active)
	if active.Fields["req_timeout"].Effective != "1m30s" {
		t.Fatal("startup did not apply saved duration")
	}
	p.mustRequest(t, http.MethodPut, "/api/v1/config", map[string]any{
		"expected_revision": before.Revision, "artifact_dir": before.ArtifactDir, "req_timeout": ".5s",
	}, http.StatusOK, nil)
	data, err := os.ReadFile(path)
	if err != nil || !bytes.Contains(data, []byte(reference)) {
		t.Fatal("saving unrelated fields disabled dotenv expansion", err)
	}
	var current settings.View
	p.mustRequest(t, http.MethodGet, "/api/v1/config", nil, http.StatusOK, &current)
	if current.Revision == before.Revision || current.ReqTimeout != ".5s" {
		t.Fatal("saved revision did not advance")
	}
	conflict := p.mustRequest(t, http.MethodPut, "/api/v1/config", map[string]any{
		"expected_revision": before.Revision, "workers": 29,
	}, http.StatusConflict, nil)
	if !bytes.Contains(conflict.body, []byte(`"error":"CONFIG_CHANGED"`)) || bytes.Contains(conflict.body, []byte(secret)) {
		t.Fatal("stale update did not return a safe conflict")
	}
	unchanged, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(unchanged, data) {
		t.Fatal("conflicting update wrote the configuration", err)
	}
	p.mustRequest(t, http.MethodGet, "/api/v1/config/runtime", nil, http.StatusOK, &active)
	if active.Fields["req_timeout"].Effective != "1m30s" {
		t.Fatal("saving a file changed live settings")
	}
	p.stop(t)
	p = startProduct(t, binary, dsn, dir, "FFUUZZ_ACCEPTANCE_ROOT="+dir)
	p.mustRequest(t, http.MethodGet, "/api/v1/config/runtime", nil, http.StatusOK, &active)
	if active.Fields["req_timeout"].Effective != "500ms" {
		t.Fatal("restart did not apply the saved duration")
	}
	// A process restart fences old drafts even when the file did not change.
	p.mustRequest(t, http.MethodPut, "/api/v1/config", map[string]any{
		"expected_revision": current.Revision, "workers": 29,
	}, http.StatusConflict, nil)
	p.mustRequest(t, http.MethodGet, "/api/v1/config", nil, http.StatusOK, &current)
	p.mustRequest(t, http.MethodPut, "/api/v1/config", map[string]any{
		"expected_revision": current.Revision, "workers": 29,
	}, http.StatusOK, nil)
	data, err = os.ReadFile(path)
	if err != nil || !strings.Contains(string(data), "FFUUZZ_WORKERS=29") || !strings.Contains(string(data), reference) {
		t.Fatal("fresh partial save failed", err)
	}
}
