package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"ffuuzz/internal/config"
	"ffuuzz/internal/settings"
)

func TestConfigRejectsUnsafeTimeoutsAtomically(t *testing.T) {
	for _, field := range []string{"req_timeout", "shutdown_timeout", "tls.handshake_timeout", "llm.timeout"} {
		for _, value := range []string{"0", "-1s", "9223372036854775807s", "invalid"} {
			t.Run(field+"/"+value, func(t *testing.T) {
				const initial = "# Keep this comment\nFFUUZZ_WORKERS=8\n"
				srv, cleanup := newTestServerWithEnv(t, initial)
				defer cleanup()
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
				response := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodPut, "/api/v1/config", strings.NewReader(string(body)))
				req.Header.Set("Content-Type", "application/json")
				srv.router.ServeHTTP(response, req)
				if response.Code != http.StatusBadRequest {
					t.Fatalf("status=%d: %s", response.Code, response.Body.String())
				}
				var failure struct {
					Fields []fieldError `json:"fields"`
				}
				if err := json.Unmarshal(response.Body.Bytes(), &failure); err != nil {
					t.Fatal(err)
				}
				if len(failure.Fields) != 1 || failure.Fields[0].Field != field {
					t.Fatalf("wrong field validation: %+v", failure.Fields)
				}
				saved, err := os.ReadFile(srv.envPath)
				if err != nil || string(saved) != initial {
					t.Fatalf("invalid update changed configuration: %q %v", saved, err)
				}
			})
		}
	}
}

func TestSavedConfigTimeoutsAgreeWithStartup(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, tc := range []struct{ value, wantReq, wantLLM string }{
		{"-1s", "3s", "2m0s"}, {"0", "3s", "2m0s"}, {"1ns", "1ns", "2m0s"},
		{"601s", "601s", "2m0s"}, {"1500ms", "1500ms", "1500ms"},
	} {
		t.Run(tc.value, func(t *testing.T) {
			t.Setenv("FFUUZZ_REQ_TIMEOUT", tc.value)
			t.Setenv("FFUUZZ_LLM_TIMEOUT", tc.value)
			cfg, err := config.Load(nil)
			if err != nil {
				t.Fatal(err)
			}
			got := settings.BuildView(map[string]string{"FFUUZZ_REQ_TIMEOUT": tc.value, "FFUUZZ_LLM_TIMEOUT": tc.value})
			if got.ReqTimeout != tc.wantReq || got.LLM.Timeout != tc.wantLLM {
				t.Fatalf("saved timeout: %+v", got)
			}
			// Successful API values and startup values represent the same deadline.
			values, err := config.ParseDotEnv([]byte("FFUUZZ_REQ_TIMEOUT="+got.ReqTimeout+"\nFFUUZZ_LLM_TIMEOUT="+got.LLM.Timeout+"\n"), nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("FFUUZZ_REQ_TIMEOUT", values["FFUUZZ_REQ_TIMEOUT"])
			t.Setenv("FFUUZZ_LLM_TIMEOUT", values["FFUUZZ_LLM_TIMEOUT"])
			roundTrip, err := config.Load(nil)
			if err != nil || roundTrip.ReqTimeout != cfg.ReqTimeout || roundTrip.LLM.Timeout != cfg.LLM.Timeout {
				t.Fatalf("API/startup timeout mismatch: %v", err)
			}
		})
	}
}

func TestConfigUsesProviderLimitsBeforeSaving(t *testing.T) {
	for _, llm := range []map[string]any{
		{"timeout": "1ns"}, {"timeout": "601s"}, {"max_tokens": 32769},
		{"base_url": "http://user:private-secret@localhost"}, {"base_url": "https://host/?token=private-secret"},
		{"model": "bad model"}, {"api_key": "secret\tkey"},
	} {
		body, err := json.Marshal(map[string]any{"llm": llm})
		if err != nil {
			t.Fatal(err)
		}
		t.Run(string(body), func(t *testing.T) {
			srv, cleanup := newTestServerWithEnv(t, "# untouched\n")
			defer cleanup()
			req := httptest.NewRequest(http.MethodPut, "/api/v1/config", strings.NewReader(string(body)))
			req.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			srv.router.ServeHTTP(response, req)
			if response.Code != http.StatusBadRequest {
				t.Fatalf("provider would reject saved settings: %d %s", response.Code, response.Body.String())
			}
			if strings.Contains(response.Body.String(), "private-secret") {
				t.Fatal("validation exposed submitted secret")
			}
			data, err := os.ReadFile(srv.envPath)
			if err != nil || string(data) != "# untouched\n" {
				t.Fatalf("invalid provider configuration saved: %q %v", data, err)
			}
		})
	}
}
