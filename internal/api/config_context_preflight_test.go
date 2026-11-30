package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestConfigContextPreflightRoundTripAndValidation(t *testing.T) {
	s, cleanup := newTestServerWithEnv(t, "# Keep the configured connection\nFFUUZZ_LLM_MODEL=fixture\nFFUUZZ_LLM_API_KEY=private-fixture\n")
	defer cleanup()
	for _, value := range []string{"llama_cpp", "", "estimate"} {
		body, err := json.Marshal(map[string]any{"llm": map[string]any{"context_preflight": value}})
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodPut, "/api/v1/config", strings.NewReader(string(body)))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.router.ServeHTTP(w, r)
		if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "private-fixture") {
			t.Fatal("safe partial preflight update failed", w.Code)
		}
		w = httptest.NewRecorder()
		s.router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/config", nil))
		var saved configResponse
		want := value
		if want == "" {
			want = "estimate"
		}
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &saved) != nil || saved.LLM.ContextPreflight != want || saved.LLM.Model != "fixture" || saved.LLM.APIKey != maskedAPIKey {
			t.Fatal("GET lost the preflight mode or existing connection")
		}
	}
	before, err := os.ReadFile(s.envPath)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPut, "/api/v1/config", strings.NewReader(`{"workers":16,"llm":{"context_preflight":"PRIVATE_INVALID_MODE"}}`))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, r)
	var failure struct {
		Fields []fieldError `json:"fields"`
	}
	if json.Unmarshal(w.Body.Bytes(), &failure) != nil || w.Code != http.StatusBadRequest || len(failure.Fields) != 1 || failure.Fields[0].Field != "llm.context_preflight" || strings.Contains(w.Body.String(), "PRIVATE_") {
		t.Fatal("invalid preflight was accepted or lacked safe field validation", w.Code)
	}
	after, err := os.ReadFile(s.envPath)
	if err != nil || string(before) != string(after) {
		t.Fatal("invalid preflight partially changed saved settings", err)
	}
}
