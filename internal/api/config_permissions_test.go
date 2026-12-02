package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSaveConfigMakesEnvPrivate(t *testing.T) {
	for _, existing := range []bool{false, true} {
		name, initial := "new", ""
		if existing {
			name, initial = "existing_world_readable", "# Keep this comment\nFFUUZZ_WORKERS=8\n"
		}
		t.Run(name, func(t *testing.T) {
			srv, cleanup := newTestServerWithEnv(t, initial)
			defer cleanup()
			if existing {
				if err := os.Chmod(srv.envPath, 0644); err != nil {
					t.Fatal(err)
				}
			}
			req := httptest.NewRequest(http.MethodPut, "/api/v1/config", strings.NewReader("{\"workers\":16}"))
			req.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			srv.router.ServeHTTP(response, req)
			if response.Code != http.StatusOK {
				t.Fatalf("save status=%d: %s", response.Code, response.Body.String())
			}
			info, err := os.Stat(srv.envPath)
			if err != nil {
				t.Fatal(err)
			}
			if mode := info.Mode().Perm(); mode != 0600 {
				t.Fatalf("saved .env permissions=%#o, want owner-only 0600", mode)
			}
			data, err := os.ReadFile(srv.envPath)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(data), "FFUUZZ_WORKERS=16") || (existing && !strings.Contains(string(data), "# Keep this comment")) {
				t.Fatalf("configuration or comments lost: %q", data)
			}
		})
	}
}

func TestSaveConfigPreservesSymlinkAndReading(t *testing.T) {
	srv, cleanup := newTestServerWithEnv(t, "")
	defer cleanup()
	target := filepath.Join(filepath.Dir(srv.envPath), "actual.env")
	initial := "# Keep this comment\nFFUUZZ_WORKERS=8\nFFUUZZ_LLM_API_KEY=example-key\n"
	if err := os.WriteFile(target, []byte(initial), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("actual.env", srv.envPath); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPut, "/api/v1/config", strings.NewReader("{\"workers\":16}"))
	req.Header.Set("Content-Type", "application/json")
	saved := httptest.NewRecorder()
	srv.router.ServeHTTP(saved, req)
	if saved.Code != http.StatusOK {
		t.Fatalf("save status=%d", saved.Code)
	}
	link, err := os.Lstat(srv.envPath)
	if err != nil || link.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("configuration symlink was replaced: error=%v", err)
	}
	info, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("symlink target permissions=%#o", info.Mode().Perm())
	}
	data, err := os.ReadFile(target)
	if err != nil || !strings.Contains(string(data), "# Keep this comment") ||
		!strings.Contains(string(data), "FFUUZZ_LLM_API_KEY=example-key") ||
		!strings.Contains(string(data), "FFUUZZ_WORKERS=16") {
		t.Fatalf("configuration content changed unexpectedly: read error=%v", err)
	}
	read := httptest.NewRecorder()
	srv.router.ServeHTTP(read, httptest.NewRequest(http.MethodGet, "/api/v1/config", nil))
	if read.Code != http.StatusOK {
		t.Fatalf("read status=%d", read.Code)
	}
	var response configResponse
	if err := json.Unmarshal(read.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Workers != 16 || response.LLM.APIKey != maskedAPIKey {
		t.Fatal("readback or API-key masking changed")
	}
}
