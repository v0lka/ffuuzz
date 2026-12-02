package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestUpdateConfigRejectsEnvInjectionWithoutWriting(t *testing.T) {
	fields := []string{
		"api_address", "proxy_address", "database_uri", "artifact_dir",
		"cert_cache.cert_dir", "llm.api_key", "llm.base_url", "llm.model",
	}
	separators := map[string]string{"LF": "\n", "CR": "\r", "CRLF": "\r\n", "NUL": "\x00"}
	for _, field := range fields {
		for name, separator := range separators {
			for _, existing := range []bool{false, true} {
				state := "missing"
				initial := ""
				if existing {
					state = "existing"
					initial = "# Keep this file intact\nFFUUZZ_WORKERS=8\n"
				}
				t.Run(field+"/"+name+"/"+state, func(t *testing.T) {
					srv, cleanup := newTestServerWithEnv(t, initial)
					defer cleanup()
					value := "safe" + separator + "FFUUZZ_API_ADDRESS=:8081"
					payload := map[string]any{"workers": 16}
					parts := strings.SplitN(field, ".", 2)
					if len(parts) == 1 {
						payload[field] = value
					} else {
						payload[parts[0]] = map[string]any{parts[1]: value}
					}
					body, err := json.Marshal(payload)
					if err != nil {
						t.Fatal(err)
					}
					req := httptest.NewRequest(http.MethodPut, "/api/v1/config", strings.NewReader(string(body)))
					req.Header.Set("Content-Type", "application/json")
					w := httptest.NewRecorder()
					srv.router.ServeHTTP(w, req)
					if w.Code != http.StatusBadRequest {
						t.Fatalf("status = %d, want 400: %s", w.Code, w.Body.String())
					}
					var response struct {
						Error  string       `json:"error"`
						Fields []fieldError `json:"fields"`
					}
					if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
						t.Fatal(err)
					}
					if response.Error != "VALIDATION_FAILED" {
						t.Fatalf("error = %q", response.Error)
					}
					found := false
					for _, validation := range response.Fields {
						if validation.Field == field && validation.Message == "must not contain line breaks or NUL" {
							found = true
						}
					}
					if !found {
						t.Fatalf("missing validation for %s: %+v", field, response.Fields)
					}
					if strings.Contains(w.Body.String(), "FFUUZZ_API_ADDRESS=:8081") {
						t.Fatal("validation response disclosed the submitted value")
					}
					content, readErr := os.ReadFile(srv.envPath)
					if existing {
						if readErr != nil || string(content) != initial {
							t.Fatalf("rejected request changed .env: %q, error: %v", content, readErr)
						}
					} else if !os.IsNotExist(readErr) {
						t.Fatalf("rejected request created .env: %q, error: %v", content, readErr)
					}
				})
			}
		}
	}
}

func TestUpdateConfigKeepsValidSingleLineValues(t *testing.T) {
	for _, value := range []string{"./artifacts", "./artifacts with spaces", "./артефакты"} {
		t.Run(value, func(t *testing.T) {
			srv, cleanup := newTestServerWithEnv(t, "# Existing configuration\nFFUUZZ_WORKERS=8\n")
			defer cleanup()
			body, err := json.Marshal(map[string]any{"artifact_dir": value, "workers": 16})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPut, "/api/v1/config", strings.NewReader(string(body)))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			srv.router.ServeHTTP(w, req)
			if w.Code != http.StatusOK {
				t.Fatalf("status = %d: %s", w.Code, w.Body.String())
			}
			get := httptest.NewRecorder()
			srv.router.ServeHTTP(get, httptest.NewRequest(http.MethodGet, "/api/v1/config", nil))
			if get.Code != http.StatusOK {
				t.Fatalf("GET status = %d: %s", get.Code, get.Body.String())
			}
			var saved configResponse
			if err := json.Unmarshal(get.Body.Bytes(), &saved); err != nil {
				t.Fatal(err)
			}
			if saved.ArtifactDir != value || saved.Workers != 16 {
				t.Fatalf("valid config changed: artifact_dir=%q workers=%d", saved.ArtifactDir, saved.Workers)
			}
		})
	}
}
