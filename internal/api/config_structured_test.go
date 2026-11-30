package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// Persist partial schema settings without clearing the model, key or other fields.
func TestConfigStructuredOutputRoundTrip(t *testing.T) {
	s, cleanup := newTestServerWithEnv(t, "# Keep the configured model\nFFUUZZ_LLM_MODEL=fixture\nFFUUZZ_LLM_API_KEY=private-fixture\n")
	defer cleanup()
	for _, value := range []string{"json_schema", "text", "", "json_object"} {
		body, _ := json.Marshal(map[string]any{"llm": map[string]any{"response_format": value}})
		r := httptest.NewRequest(http.MethodPut, "/api/v1/config", strings.NewReader(string(body)))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.router.ServeHTTP(w, r)
		if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "private-fixture") {
			t.Fatal("safe partial settings update failed", w.Code)
		}
		w = httptest.NewRecorder()
		s.router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/config", nil))
		var saved configResponse
		if json.Unmarshal(w.Body.Bytes(), &saved) != nil || saved.LLM.Model != "fixture" || saved.LLM.APIKey != maskedAPIKey {
			t.Fatal("schema setting discarded existing configuration")
		}
		want := value
		if want == "" {
			want = "text"
		}
		if saved.LLM.ResponseFormat != want {
			t.Fatal("GET did not resolve the saved output format")
		}
	}
	before, err := os.ReadFile(s.envPath)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPut, "/api/v1/config", strings.NewReader(`{"workers":16,"llm":{"response_format":"unsupported"}}`))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, r)
	after, err := os.ReadFile(s.envPath)
	if err != nil || w.Code != http.StatusBadRequest || string(before) != string(after) {
		t.Fatal("invalid output format partially changed the saved settings")
	}
}
