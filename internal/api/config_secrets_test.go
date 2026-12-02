package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
)

func TestConfigReferencesCannotRevealSecrets(t *testing.T) {
	t.Setenv("FFUUZZ_TEST_PROCESS_SECRET", "PRIVATE_PROCESS_VALUE")
	initial := "FFUUZZ_LLM_API_KEY=PRIVATE_FILE_VALUE\nFFUUZZ_ARTIFACT_DIR=${FFUUZZ_TEST_PROCESS_SECRET}\nFFUUZZ_LLM_MODEL=$FFUUZZ_LLM_API_KEY\n"
	srv, cleanup := newTestServerWithEnv(t, initial)
	defer cleanup()
	w := httptest.NewRecorder()
	srv.router.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/config", nil))
	if w.Code != 200 || strings.Contains(w.Body.String(), "PRIVATE_") {
		t.Fatalf("secret leaked: %d %s", w.Code, w.Body.String())
	}
	var got configResponse
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.ArtifactDir != "${FFUUZZ_TEST_PROCESS_SECRET}" || got.LLM.Model != "$FFUUZZ_LLM_API_KEY" {
		t.Fatal("literal references not preserved", got.ArtifactDir, got.LLM.Model)
	}
	// Public PUT fields must not turn GET into a process environment reader.
	req := httptest.NewRequest("PUT", "/api/v1/config", strings.NewReader(`{"artifact_dir":"$FFUUZZ_TEST_PROCESS_SECRET"}`))
	req.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	srv.router.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	w = httptest.NewRecorder()
	srv.router.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/config", nil))
	if strings.Contains(w.Body.String(), "PRIVATE_") {
		t.Fatal("PUT/GET revealed a secret")
	}
}

func TestConcurrentConfigUpdatesKeepBothFields(t *testing.T) {
	srv, cleanup := newTestServerWithEnv(t, "# preserved\n")
	defer cleanup()
	workers, rps := 17, 73
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, req := range []configUpdateRequest{{Workers: &workers}, {RPS: &rps}} {
		wg.Add(1)
		go func(req configUpdateRequest) { defer wg.Done(); errs <- srv.settings.Save(context.Background(), req) }(req)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(srv.envPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"# preserved", "FFUUZZ_WORKERS=17", "FFUUZZ_RPS=73"} {
		if !strings.Contains(string(data), want) {
			t.Fatal("concurrent update lost", want)
		}
	}
}
