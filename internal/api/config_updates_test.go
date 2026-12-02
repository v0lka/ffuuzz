package api

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"ffuuzz/internal/config"
)

func TestConfigPartialUpdatesDoNotChangeOmittedFields(t *testing.T) {
	initial := "FFUUZZ_LLM_ENABLED=true\nFFUUZZ_LLM_MODEL=before\nFFUUZZ_LLM_MAX_TOKENS=1024\n" +
		"FFUUZZ_TLS_DISABLE_SESSION_TICKETS=true\nFFUUZZ_CERT_MEMORY_ONLY=true\nFFUUZZ_CERT_CACHE_MAX_ENTRIES=99\n"
	s, cleanup := newTestServerWithEnv(t, initial)
	defer cleanup()
	for _, body := range []string{
		`{"llm":{"model":"after"}}`,
		`{"tls":{"min_version":"1.3"}}`,
		`{"cert_cache":{"cert_dir":"private"}}`,
	} {
		w := httptest.NewRecorder()
		s.router.ServeHTTP(w, httptest.NewRequest("PUT", "/api/v1/config", strings.NewReader(body)))
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	data, err := os.ReadFile(s.envPath)
	if err != nil {
		t.Fatal(err)
	}
	got, err := config.ParseDotEnv(data, nil)
	if err != nil {
		t.Fatal(err)
	}
	for key, value := range map[string]string{
		"FFUUZZ_LLM_ENABLED": "true", "FFUUZZ_LLM_MODEL": "after", "FFUUZZ_LLM_MAX_TOKENS": "1024",
		"FFUUZZ_TLS_DISABLE_SESSION_TICKETS": "true", "FFUUZZ_CERT_MEMORY_ONLY": "true", "FFUUZZ_CERT_CACHE_MAX_ENTRIES": "99",
	} {
		if got[key] != value {
			t.Error(key, got[key], value)
		}
	}
}

func TestConfigExplicitEmptyFalseAndZeroArePreserved(t *testing.T) {
	s, cleanup := newTestServerWithEnv(t, "FFUUZZ_LLM_API_KEY=private\nFFUUZZ_LLM_BASE_URL=http://old\nFFUUZZ_LLM_ENABLED=true\nFFUUZZ_LLM_MAX_TOKENS=128\n")
	defer cleanup()
	body := `{"llm":{"api_key":"","base_url":"","enabled":false,"max_tokens":0}}`
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, httptest.NewRequest("PUT", "/api/v1/config", strings.NewReader(body)))
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	data, _ := os.ReadFile(s.envPath)
	got, err := config.ParseDotEnv(data, nil)
	if err != nil {
		t.Fatal(err)
	}
	// The default false value may be represented by a commented assignment.
	if got["FFUUZZ_LLM_API_KEY"] != "" || got["FFUUZZ_LLM_BASE_URL"] != "" ||
		got["FFUUZZ_LLM_ENABLED"] == "true" || got["FFUUZZ_LLM_MAX_TOKENS"] != "0" || strings.Contains(string(data), "private") {
		t.Fatal("explicit update lost", got)
	}
	w = httptest.NewRecorder()
	s.router.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/config", nil))
	var response configResponse
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.LLM.APIKey != "" || response.LLM.Enabled || response.LLM.BaseURL != "" {
		t.Fatal(response.LLM)
	}
}

func TestConfigSaveRemovesDuplicateDeclarations(t *testing.T) {
	for _, rps := range []int{19, 50} {
		s, cleanup := newTestServerWithEnv(t, "# Keep this comment\n# FFUUZZ_RPS=10\nFFUUZZ_RPS=25\n export FFUUZZ_RPS=30\nOTHER=value\n")
		body, _ := json.Marshal(map[string]int{"rps": rps})
		w := httptest.NewRecorder()
		s.router.ServeHTTP(w, httptest.NewRequest("PUT", "/api/v1/config", strings.NewReader(string(body))))
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
		data, _ := os.ReadFile(s.envPath)
		if strings.Count(string(data), "FFUUZZ_RPS=") != 1 || !strings.Contains(string(data), "# Keep this comment") || !strings.Contains(string(data), "OTHER=value") {
			t.Fatal(string(data))
		}
		got, err := config.ParseDotEnv(data, os.LookupEnv)
		if err != nil {
			t.Fatal(err)
		}
		if rps == 19 && got["FFUUZZ_RPS"] != "19" || rps == 50 && got["FFUUZZ_RPS"] != "" {
			t.Fatal(got)
		}
		cleanup()
	}
}

func TestConfigStringsRoundTripThroughAPIAndStartupParser(t *testing.T) {
	t.Setenv("FFUUZZ_LITERAL_TEST", "must-not-expand")
	values := []string{
		"space # comment", "$FFUUZZ_LITERAL_TEST", "${FFUUZZ_LITERAL_TEST}",
		"double \"quoted\" and 'single'", "trailing\\", "back\\slash$FFUUZZ_LITERAL_TEST",
		"apostrophe's value", "  padded  ", "Привет 🌍", "__FFUUZZ_DOTENV_LITERAL__$unknown",
	}
	for _, value := range values {
		s, cleanup := newTestServerWithEnv(t, "FFUUZZ_ARTIFACT_DIR=old\n")
		body, _ := json.Marshal(map[string]string{"artifact_dir": value})
		w := httptest.NewRecorder()
		s.router.ServeHTTP(w, httptest.NewRequest("PUT", "/api/v1/config", strings.NewReader(string(body))))
		if w.Code != 200 {
			t.Fatalf("%q: %d %s", value, w.Code, w.Body.String())
		}
		data, _ := os.ReadFile(s.envPath)
		for _, lookup := range []func(string) (string, bool){nil, os.LookupEnv} {
			got, err := config.ParseDotEnv(data, lookup)
			if err != nil || got["FFUUZZ_ARTIFACT_DIR"] != value {
				t.Fatalf("%q round-trip: %q %v", value, got["FFUUZZ_ARTIFACT_DIR"], err)
			}
		}
		w = httptest.NewRecorder()
		s.router.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/config", nil))
		var got configResponse
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.ArtifactDir != value {
			t.Fatal("GET changed literal", value, got.ArtifactDir, err)
		}
		cleanup()
	}
}
