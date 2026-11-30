package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// Local model settings must survive saving and a later model replacement.
func TestUpdateConfig_LocalLLMCanBeReconfigured(t *testing.T) {
	srv, cleanup := newTestServerWithEnv(t, "FFUUZZ_LLM_ENABLED=false\n")
	defer cleanup()

	for _, modelName := range []string{"fixture-local-a", "fixture-local-b"} {
		body := `{"llm":{"enabled":true,"provider":"openai","base_url":"http://127.0.0.1:1234/v1","model":"` + modelName + `","max_tokens":1024,"timeout":"2m"}}`
		req := httptest.NewRequest(http.MethodPut, "/api/v1/config", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		srv.router.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("save %s: status = %d, want 200: %s", modelName, w.Code, w.Body.String())
		}
		if !strings.Contains(w.Body.String(), "next restart") {
			t.Fatal("save response must explain when the change takes effect")
		}

		// Read through the public handler so the test also verifies persisted settings.
		w = httptest.NewRecorder()
		srv.router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/config", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("read settings: status = %d, want 200", w.Code)
		}
		var resp configResponse
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if !resp.LLM.Enabled || resp.LLM.Provider != "openai" || resp.LLM.Model != modelName || resp.LLM.BaseURL != "http://127.0.0.1:1234/v1" {
			t.Fatalf("local model settings did not round-trip: %+v", resp.LLM)
		}
		if resp.LLM.APIKey != "" || resp.LLM.MaxTokens != 1024 || resp.LLM.Timeout != "2m" {
			t.Fatalf("unexpected local settings: %+v", resp.LLM)
		}
	}
}

// A mistyped provider must not overwrite a working local configuration.
func TestUpdateConfig_UnknownLLMProviderPreservesFile(t *testing.T) {
	const initial = "FFUUZZ_LLM_ENABLED=false\nFFUUZZ_LLM_PROVIDER=openai\nFFUUZZ_LLM_MODEL=fixture-local-a\n"
	srv, cleanup := newTestServerWithEnv(t, initial)
	defer cleanup()

	req := httptest.NewRequest(http.MethodPut, "/api/v1/config", strings.NewReader(`{"llm":{"provider":"unknown-provider"}}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	srv.router.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400: %s", w.Code, w.Body.String())
	}
	var resp struct {
		Error  string       `json:"error"`
		Fields []fieldError `json:"fields"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Error != "VALIDATION_FAILED" || len(resp.Fields) != 1 || resp.Fields[0].Field != "llm.provider" {
		t.Fatalf("unexpected provider validation response: %+v", resp)
	}
	data, err := os.ReadFile(srv.envPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != initial {
		t.Fatal("invalid provider changed the saved configuration")
	}
}
