package llm

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/config"
	"ffuuzz/internal/model"
	"ffuuzz/internal/triage"
	"github.com/rs/zerolog"
)

// SDK wrapping must preserve distinct safe failures without retrying a model call.
func TestSp4rkPreservesProviderFailureCategories(t *testing.T) {
	for _, tc := range []struct {
		status int
		code   string
	}{
		{401, "LLM_AUTH_FAILED"}, {403, "LLM_AUTH_FAILED"},
		{404, "LLM_MODEL_UNAVAILABLE"}, {429, "LLM_RATE_LIMITED"},
		{500, "LLM_UNAVAILABLE"}, {503, "LLM_UNAVAILABLE"},
		{400, "LLM_REQUEST_FAILED"},
	} {
		t.Run(tc.code+http.StatusText(tc.status), func(t *testing.T) {
			var calls atomic.Int32
			p := fixtureProvider(t, "openai", func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(`{"error":"PRIVATE_PROVIDER_BODY PRIVATE_AUTH"}`))
			}, time.Second)
			workflows := []func() error{
				func() error {
					_, err := p.AnalyzeFinding(context.Background(), triage.LLMAnalysisRequest{})
					return err
				},
				func() error {
					_, err := p.GenerateDescription(context.Background(), triage.LLMDescriptionRequest{})
					return err
				},
				func() error {
					_, err := p.GenerateReport(context.Background(), []triage.LLMReportInput{{ID: "f1"}})
					return err
				},
			}
			for _, run := range workflows {
				err := run()
				var failure *model.LLMError
				if !errors.As(err, &failure) || failure.Code != tc.code || strings.Contains(err.Error(), "PRIVATE_") {
					t.Fatalf("provider failure category was lost or disclosed private data: %v", err)
				}
			}
			if calls.Load() != int32(len(workflows)) {
				t.Fatal("a failed workflow retried inference", calls.Load())
			}
		})
	}
}

// The SDK must not infer a hosted protocol from a locally loaded model's name.
func TestSp4rkLocalProtocolAndEmptyCredentials(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "PRIVATE_HOSTED_KEY")
	t.Setenv("OPENAI_BASE_URL", "https://PRIVATE_HOSTED.invalid")
	t.Setenv("OPENAI_ORG_ID", "PRIVATE_HOSTED_ORG")
	t.Setenv("OPENAI_PROJECT_ID", "PRIVATE_HOSTED_PROJECT")
	for _, model := range []string{"openai/gpt-oss-20b", "gpt-5-local", "claude-local", "gemma-local"} {
		t.Run(model, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				var req struct{ Model string }
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
				}
				if r.Method != "POST" || r.URL.Path != "/custom/v1/chat/completions" || req.Model != model || strings.Contains(r.Header.Get("Authorization"), "PRIVATE_") || r.Header.Get("OpenAI-Organization") != "" || r.Header.Get("OpenAI-Project") != "" {
					t.Error("SDK changed the local protocol, model or credentials")
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(providerEnvelope("openai", validAnalysis, "stop"))
			}))
			defer server.Close()
			p, err := NewProvider(config.LLMConfig{Enabled: true, Model: model, BaseURL: server.URL + "/custom/v1/", Timeout: time.Second}, zerolog.Nop())
			if err != nil {
				t.Fatal(err)
			}
			if calls.Load() != 0 {
				t.Fatal("constructing the SDK performed model discovery")
			}
			a, err := p.AnalyzeFinding(context.Background(), triage.LLMAnalysisRequest{})
			if err != nil || a.ModelUsed != "openai/"+model || calls.Load() != 1 {
				t.Fatalf("local model identity lost: %v", err)
			}
		})
	}
}

// These envelope fields are discarded by SDK normalization and need admission checks.
func TestSp4rkRejectsDiscardedEnvelopeFields(t *testing.T) {
	for _, mode := range []string{"multiple_choices", "refusal", "function_call", "control_suffix", "reasoning_only"} {
		t.Run(mode, func(t *testing.T) {
			p := fixtureProvider(t, "openai", func(w http.ResponseWriter, _ *http.Request) {
				env := providerEnvelope("openai", validAnalysis, "stop")
				choices := env["choices"].([]any)
				message := choices[0].(map[string]any)["message"].(map[string]any)
				switch mode {
				case "multiple_choices":
					env["choices"] = append(choices, choices[0])
				case "refusal":
					message["refusal"] = "PRIVATE_REFUSAL"
				case "function_call":
					message["function_call"] = map[string]string{"name": "PRIVATE_TOOL", "arguments": "{}"}
				case "control_suffix":
					message["content"] = validAnalysis + "\x00\u200b"
				case "reasoning_only":
					message["content"], message["reasoning_content"] = "", validAnalysis
				}
				_ = json.NewEncoder(w).Encode(env)
			}, time.Second)
			if a, err := p.AnalyzeFinding(context.Background(), triage.LLMAnalysisRequest{}); err == nil || a != nil || strings.Contains(err.Error(), "PRIVATE_") {
				t.Fatal("SDK accepted an incomplete/ambiguous answer or disclosed provider text")
			}
		})
	}
}

// A dropped connection must not become another physical model request.
func TestSp4rkTransportFailureIsSingleAttempt(t *testing.T) {
	var calls atomic.Int32
	p := fixtureProvider(t, "openai", func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		_ = conn.Close()
	}, 3*time.Second)
	started := time.Now()
	if _, err := p.GenerateDescription(context.Background(), triage.LLMDescriptionRequest{}); err == nil {
		t.Fatal("dropped connection accepted")
	}
	if calls.Load() != 1 || time.Since(started) > time.Second {
		t.Fatalf("hidden SDK retries: calls=%d", calls.Load())
	}
}

// Same model name on two endpoints must not mix credentials, grammar or budgets.
func TestSp4rkConcurrentProfileAndWorkflowIsolation(t *testing.T) {
	var profiles []config.LLMBackendConfig
	for _, format := range []string{"text", "json_schema"} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				Model     string `json:"model"`
				MaxTokens int    `json:"max_tokens"`
				Format    *struct {
					Type string `json:"type"`
				} `json:"response_format"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
			}
			if req.Model != "same/model" || r.Header.Get("Authorization") != "Bearer "+format {
				t.Error("parallel profiles exchanged model/credentials")
			}
			content := validAnalysis
			if req.MaxTokens == 256 {
				content = "Synthetic description.  \n"
				if req.Format != nil {
					t.Error("grammar leaked into text workflow")
				}
			} else if req.MaxTokens != 512 || req.Format == nil || req.Format.Type != format {
				t.Error("parallel workflow lost grammar or token budget")
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(providerEnvelope("openai", content, "stop"))
		}))
		t.Cleanup(server.Close)
		profiles = append(profiles, config.LLMBackendConfig{ID: format, Config: config.LLMConfig{
			Enabled: true, Model: "same/model", APIKey: format, BaseURL: server.URL + "/v1", ResponseFormat: format, MaxTokens: 512, Timeout: 3 * time.Second,
		}})
	}
	registry, err := NewRegistry(config.LLMConfig{}, profiles, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for _, profile := range profiles {
		p, err := registry.Get(profile.ID)
		if err != nil {
			t.Fatal(err)
		}
		for range 8 {
			wg.Go(func() {
				a, err := p.AnalyzeFinding(context.Background(), triage.LLMAnalysisRequest{})
				if err != nil || a.ModelUsed != "openai/same/model" {
					t.Errorf("parallel analysis: %v", err)
				}
			})
			wg.Go(func() {
				text, err := p.GenerateDescription(context.Background(), triage.LLMDescriptionRequest{})
				if err != nil || text != "Synthetic description.  \n" {
					t.Errorf("parallel description changed: %v", err)
				}
			})
		}
	}
	wg.Wait()
}
