package llm

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"ffuuzz/internal/config"
	"ffuuzz/internal/model"
	"ffuuzz/internal/triage"
)

const validAnalysis = `{"classification":"Unconfirmed Indicator","severity":"LOW","confidence":0.6,"exploitability":"Requires independent verification","remediation":"Review the input handling","description":"A reproducible difference was observed","root_cause":{"category":"unknown","confidence":0,"summary":"No supported candidate error diagnostic is available","evidence":[]}}`

// Use loopback fixtures exclusively; tests never contact hosted APIs or a real model.
func fixtureProvider(t *testing.T, kind string, handler http.HandlerFunc, timeout time.Duration) triage.LLMProvider {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		handler(w, r)
	}))
	t.Cleanup(server.Close)
	base := server.URL
	if kind == "openai" {
		base += "/v1"
	}
	p, err := NewProvider(config.LLMConfig{Enabled: true, Provider: kind, APIKey: "fixture-key", Model: "fixture-model", BaseURL: base, MaxTokens: 512, Timeout: timeout}, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// Emit each provider's actual non-streaming response envelope.
func providerEnvelope(_ string, content, reason string) map[string]any {
	return map[string]any{"choices": []any{map[string]any{"index": 0, "finish_reason": reason, "message": map[string]any{"role": "assistant", "content": content}}}}
}

func stopReason(_ string) string { return "stop" }

// Accept one compatible protocol, optional authentication, and a replaceable model.
func TestProviderConfiguration(t *testing.T) {
	if p, err := NewProvider(config.LLMConfig{}, zerolog.Nop()); err != nil || p != nil {
		t.Fatal("disabled provider was constructed", err)
	}
	for _, change := range []func(*config.LLMConfig){
		func(c *config.LLMConfig) { c.Provider = "anthropic" }, func(c *config.LLMConfig) { c.Provider = "ollama" },
		func(c *config.LLMConfig) { c.Provider = "PRIVATE_PROVIDER" }, func(c *config.LLMConfig) { c.Model = "" },
		func(c *config.LLMConfig) { c.Model = "bad\nmodel" }, func(c *config.LLMConfig) { c.APIKey = "PRIVATE_KEY\r\nx:y" },
		func(c *config.LLMConfig) { c.APIKey = strings.Repeat("x", 8193) }, func(c *config.LLMConfig) { c.MaxTokens = -1 },
		func(c *config.LLMConfig) { c.MaxTokens = 32769 }, func(c *config.LLMConfig) { c.Timeout = -time.Second },
		func(c *config.LLMConfig) { c.Timeout = 11 * time.Minute },
	} {
		cfg := config.LLMConfig{Enabled: true, Provider: "openai", Model: "fixture-model"}
		change(&cfg)
		if p, err := NewProvider(cfg, zerolog.Nop()); err == nil || p != nil || strings.Contains(err.Error(), "PRIVATE_") {
			t.Fatal("invalid settings accepted or disclosed")
		}
	}
	for _, base := range []string{"file:///PRIVATE_PATH", "/api", "http://user:PRIVATE_PASS@localhost", "http://127.0.0.1/?token=PRIVATE_KEY", "http://127.0.0.1/#", "http://127.0.0.1/?"} {
		if p, err := NewProvider(config.LLMConfig{Enabled: true, Provider: "openai", Model: "fixture-model", BaseURL: base}, zerolog.Nop()); err == nil || p != nil || strings.Contains(err.Error(), "PRIVATE_") {
			t.Fatal("malformed endpoint accepted")
		}
	}
	p, err := NewProvider(config.LLMConfig{Enabled: true, Model: "future-model"}, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	local := p.(*provider)
	if local.ModelIdentity() != "openai/future-model" || local.timeout != 120*time.Second || local.maxTokens != 4096 {
		t.Fatal("local defaults lost model flexibility")
	}
}

// Inspect the actual LM Studio wire contract and workflow-specific token budgets.
func TestProviderAnalysisAndTextContracts(t *testing.T) {
	var calls atomic.Int32
	p := fixtureProvider(t, "openai", func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if r.Method != "POST" || r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer fixture-key" {
			t.Error("incorrect local model request")
		}
		var req struct {
			Model    string `json:"model"`
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
			MaxTokens      int             `json:"max_tokens"`
			ResponseFormat json.RawMessage `json:"response_format"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		if req.Model != "fixture-model" || len(req.Messages) != 2 || !strings.Contains(req.Messages[0].Content, "untrusted evidence") || !strings.Contains(req.Messages[1].Content, "JSON evidence") {
			t.Error("evidence boundary lost")
		}
		if req.MaxTokens != map[int32]int{1: 512, 2: 256, 3: 512}[n] {
			t.Error("token budget lost")
		}
		if (len(req.ResponseFormat) > 0) != (n == 1 || n == 3) {
			t.Error("wrong structured-output mode")
		}
		content := "Advisory text."
		if n == 3 {
			content = `{"finding_order":["finding"],"next_steps":[]}`
		}
		if n == 1 {
			content = validAnalysis
		}
		_ = json.NewEncoder(w).Encode(providerEnvelope("openai", content, "stop"))
	}, 2*time.Second)
	a, err := p.AnalyzeFinding(context.Background(), triage.LLMAnalysisRequest{Endpoint: "/users", ResponseSnippet: "untrusted input"})
	if err != nil || a.ModelUsed != "openai/fixture-model" || a.Severity != model.SeverityLow || a.Confidence != 0.6 || a.AnalyzedAt.IsZero() {
		t.Fatal("invalid analysis", a, err)
	}
	if text, err := p.GenerateDescription(context.Background(), triage.LLMDescriptionRequest{Endpoint: "/users"}); err != nil || text != "Advisory text." {
		t.Fatal("description failed", err)
	}
	if text, err := p.GenerateReport(context.Background(), []triage.LLMReportInput{{ID: "finding"}}); err != nil || !strings.Contains(text, "Finding finding") {
		t.Fatal("report failed", err)
	}
	if calls.Load() != 3 {
		t.Fatal("unexpected generation calls")
	}
}

func TestAnalysisRejectsAmbiguousOrInvalidJSON(t *testing.T) {
	cases := []string{
		"null", "[]", "{}", validAnalysis + " {}", validAnalysis + " trailing",
		strings.Replace(validAnalysis, `"severity":"LOW"`, `"severity":"LOW","severity":"HIGH"`, 1),
		strings.Replace(validAnalysis, `"severity"`, `"Severity"`, 1),
		strings.Replace(validAnalysis, `"LOW"`, `"UNKNOWN"`, 1),
		strings.Replace(validAnalysis, `"LOW"`, "null", 1),
		strings.Replace(validAnalysis, "0.6", "null", 1),
		strings.Replace(validAnalysis, "0.6", "1.1", 1),
		strings.Replace(validAnalysis, "0.6", "-0.1", 1),
		strings.Replace(validAnalysis, "0.6", `"0.6"`, 1),
		strings.Replace(validAnalysis, "0.6", "1e999", 1),
		strings.Replace(validAnalysis, `"description":`, `"unknown":`, 1),
		strings.Replace(validAnalysis, `"Unconfirmed Indicator"`, `""`, 1),
		strings.Replace(validAnalysis, "Unconfirmed Indicator", strings.Repeat("x", 513), 1),
		strings.Repeat(" ", maxAnalysisBytes) + validAnalysis,
		string([]byte{0xff}) + validAnalysis,
	}
	for i, content := range cases {
		if result, err := parseAnalysisJSON(content); err == nil || result != nil {
			t.Errorf("case %d accepted", i)
		}
	}
	lower := strings.Replace(validAnalysis, `"LOW"`, `" low "`, 1)
	if _, err := parseAnalysisJSON(lower); err != nil {
		t.Fatal(err)
	}

}

func TestProviderRejectsIncompleteOutputs(t *testing.T) {
	for _, kind := range []string{"openai"} {
		for _, mode := range []string{"truncated", "wrong_confidence", "empty", "wrong_role", "tool", "oversized_text"} {
			t.Run(kind+"/"+mode, func(t *testing.T) {
				p := fixtureProvider(t, kind, func(w http.ResponseWriter, r *http.Request) {
					content, reason := validAnalysis, stopReason(kind)
					switch mode {
					case "truncated":
						reason = "length"
					case "wrong_confidence":
						content = strings.Replace(validAnalysis, "0.6", "2", 1)
					case "empty":
						content = ""
					case "oversized_text":
						content = strings.Repeat("x", maxTextBytes+1)
					}
					env := providerEnvelope(kind, content, reason)
					if mode == "wrong_role" || mode == "tool" {
						message := env["choices"].([]any)[0].(map[string]any)["message"].(map[string]any)
						if mode == "tool" {
							message["tool_calls"] = []any{map[string]any{"id": "x", "type": "function"}}
						} else {
							message["role"] = "user"
						}
					}
					_ = json.NewEncoder(w).Encode(env)
				}, 2*time.Second)
				if mode == "oversized_text" {
					if _, err := p.GenerateDescription(context.Background(), triage.LLMDescriptionRequest{}); err == nil {
						t.Fatal("oversized text accepted")
					}
				} else if result, err := p.AnalyzeFinding(context.Background(), triage.LLMAnalysisRequest{}); err == nil || result != nil {
					t.Fatal("invalid result accepted")
				}
			})
		}
	}
}

func TestProviderTransportLimitsAndRedaction(t *testing.T) {
	const secret = "fixture-private-data"
	for _, kind := range []string{"openai"} {
		for _, mode := range []string{"redirect", "http_error", "declared_oversize", "chunked_oversize", "bad_json"} {
			t.Run(kind+"/"+mode, func(t *testing.T) {
				var destinations, calls atomic.Int32
				destination := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { destinations.Add(1) }))
				defer destination.Close()
				p := fixtureProvider(t, kind, func(w http.ResponseWriter, r *http.Request) {
					calls.Add(1)
					switch mode {
					case "redirect":
						w.Header().Set("Location", destination.URL+"/"+secret)
						w.WriteHeader(http.StatusTemporaryRedirect)
					case "http_error":
						w.WriteHeader(http.StatusTooManyRequests)
						_, _ = io.WriteString(w, secret)
					case "declared_oversize":
						w.Header().Set("Content-Length", "1048577")
						w.WriteHeader(http.StatusOK)
					case "chunked_oversize":
						w.WriteHeader(http.StatusOK)
						w.(http.Flusher).Flush()
						_, _ = io.WriteString(w, strings.Repeat("x", maxProviderResponseBytes+1))
					default:
						_, _ = io.WriteString(w, `{"choices":"`+secret+`"}`)
					}
				}, 2*time.Second)
				result, err := p.AnalyzeFinding(context.Background(), triage.LLMAnalysisRequest{})
				if err == nil || result != nil {
					t.Fatal("bad response accepted")
				}
				if strings.Contains(err.Error(), secret) {
					t.Fatal("error leaked provider data")
				}
				if calls.Load() != 1 || destinations.Load() != 0 {
					t.Fatalf("requests=%d redirected=%d", calls.Load(), destinations.Load())
				}
			})
		}
	}
}

func TestProviderCancellationAndInputBudgets(t *testing.T) {
	for _, kind := range []string{"openai"} {
		t.Run(kind, func(t *testing.T) {
			var calls atomic.Int32
			p := fixtureProvider(t, kind, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				select {
				case <-r.Context().Done():
				case <-time.After(time.Second):
				}
			}, 25*time.Millisecond)
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			if _, err := p.AnalyzeFinding(ctx, triage.LLMAnalysisRequest{}); !errors.Is(err, context.Canceled) {
				t.Fatalf("cancel: %v", err)
			}
			if _, err := p.AnalyzeFinding(context.Background(), triage.LLMAnalysisRequest{}); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("timeout: %v", err)
			}
			// Isolate rejected-input checks from late arrival of the timed-out request.
			var rejectedCalls atomic.Int32
			p = fixtureProvider(t, kind, func(w http.ResponseWriter, r *http.Request) {
				rejectedCalls.Add(1)
				_ = json.NewEncoder(w).Encode(providerEnvelope(kind, validAnalysis, stopReason(kind)))
			}, time.Second)
			if _, err := p.AnalyzeFinding(context.Background(), triage.LLMAnalysisRequest{Endpoint: strings.Repeat("x", maxPromptBytes+1)}); err == nil {
				t.Fatal("large analysis input accepted")
			}
			if _, err := p.AnalyzeFinding(context.Background(), triage.LLMAnalysisRequest{PreviousAnalysis: &model.LLMAnalysis{Description: strings.Repeat("x", maxPromptBytes+1)}}); err == nil {
				t.Fatal("large previous analysis accepted")
			}
			for _, evidence := range []*model.FindingEvidence{
				{CandidateResponse: &model.EvidenceResponse{Body: model.EvidenceBody{JSONShape: strings.Repeat("x", maxPromptBytes+1)}}},
				{Limitations: make([]string, 10000)},
				{Limitations: []string{string([]byte{0xff})}},
			} {
				if _, err := p.AnalyzeFinding(context.Background(), triage.LLMAnalysisRequest{Evidence: evidence}); err == nil {
					t.Fatal("oversized or invalid evidence accepted")
				}
			}
			if _, err := p.GenerateDescription(context.Background(), triage.LLMDescriptionRequest{Endpoint: strings.Repeat("\x00", maxPromptBytes/3)}); err == nil {
				t.Fatal("escaped prompt overflow accepted")
			}
			if _, err := p.GenerateReport(context.Background(), make([]triage.LLMReportInput, 1001)); err == nil {
				t.Fatal("large report input accepted")
			}
			if rejectedCalls.Load() != 0 {
				t.Fatal("rejected input sent to provider")
			}
		})
	}
}

func TestLocalProviderConcurrentReuse(t *testing.T) {
	p := fixtureProvider(t, "openai", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(providerEnvelope("openai", validAnalysis, "stop"))
	}, 2*time.Second)
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			a, err := p.AnalyzeFinding(context.Background(), triage.LLMAnalysisRequest{FindingID: "fixture"})
			if err != nil || a == nil {
				t.Errorf("concurrent analysis failed: %v", err)
			}
		})
	}
	wg.Wait()
}

// End-to-end enrichment preserves the original finding and selects its actual evidence.
func TestProviderThroughTriagerKeepsFormalStatus(t *testing.T) {
	for _, kind := range []string{"openai"} {
		t.Run(kind, func(t *testing.T) {
			p := fixtureProvider(t, kind, func(w http.ResponseWriter, r *http.Request) {
				data, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				if !strings.Contains(string(data), "sql syntax") || strings.Contains(string(data), "wrong-login-body") || strings.Contains(string(data), "PRIVATE_") {
					t.Error("wrong exchange sent as evidence")
				}
				_ = json.NewEncoder(w).Encode(providerEnvelope(kind, validAnalysis, stopReason(kind)))
			}, 2*time.Second)
			triager := triage.NewLLMTriager(p, zerolog.Nop())
			finding := &model.Finding{ID: "finding", Status: model.FindingConfirmed, Severity: model.SeverityHigh, Details: model.FindingDetails{HTTPStatus: 500, BaselineStatus: 201}}
			before, _ := json.Marshal(finding)
			index := 1
			artifact := &model.ArtifactPayload{MatchedExchangeIndex: &index, Session: model.RecordingSession{Entries: []model.Exchange{
				{Response: model.ResponseData{BodyB64: base64.StdEncoding.EncodeToString([]byte("wrong-login-body"))}},
				{Response: model.ResponseData{Status: 500, BodyB64: base64.StdEncoding.EncodeToString([]byte("SQL syntax PRIVATE_FAILURE"))}},
			}}}
			result, err := triager.AnalyzeFinding(context.Background(), finding, artifact)
			if err != nil || result == nil {
				t.Fatalf("triager analysis failed: %v", err)
			}
			after, _ := json.Marshal(finding)
			if string(before) != string(after) {
				t.Fatal("LLM enrichment altered the formal finding")
			}
		})
	}
}

// Accepted arbitrary model output must always satisfy the persisted analysis contract.
func FuzzAnalysisJSON(f *testing.F) {
	for _, seed := range []string{validAnalysis, "null", "{}", validAnalysis + " {}", `{"classification":"x","confidence":NaN}`} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, content string) {
		result, err := parseAnalysisJSON(content)
		if err != nil {
			return
		}
		if result == nil || result.Confidence < 0 || result.Confidence > 1 || result.Classification == "" || result.AnalyzedAt.IsZero() {
			t.Fatal("invalid analysis accepted")
		}
		switch result.Severity {
		case model.SeverityCritical, model.SeverityHigh, model.SeverityMedium, model.SeverityLow, model.SeverityInfo:
		default:
			t.Fatal("invalid severity accepted")
		}
	})
}

// Explicit FFUUZZ settings must not inherit unrelated SDK credentials or endpoints.
// No hosted SDK defaults or credentials participate in local model construction.
func TestLocalProviderIgnoresHostedEnvironment(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "PRIVATE_OTHER_KEY")
	t.Setenv("OPENAI_BASE_URL", "https://PRIVATE_REMOTE.invalid")
	p := fixtureProvider(t, "openai", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fixture-key" {
			t.Error("unrelated credentials inherited")
		}
		_ = json.NewEncoder(w).Encode(providerEnvelope("openai", validAnalysis, "stop"))
	}, time.Second)
	if _, err := p.AnalyzeFinding(context.Background(), triage.LLMAnalysisRequest{}); err != nil {
		t.Fatal(err)
	}
}

func TestProviderAnalysisParsingPolicy(t *testing.T) {
	for _, kind := range []string{"openai"} {
		for _, format := range []string{"plain", "fenced", "prose"} {
			t.Run(kind+"/"+format, func(t *testing.T) {
				content := validAnalysis
				switch format {
				case "fenced":
					content = "```json\n" + content + "\n```"
				case "prose":
					content = "Analysis: " + content
				}
				p := fixtureProvider(t, kind, func(w http.ResponseWriter, _ *http.Request) {
					if err := json.NewEncoder(w).Encode(providerEnvelope(kind, content, stopReason(kind))); err != nil {
						t.Error(err)
					}
				}, time.Second)
				analysis, err := p.AnalyzeFinding(context.Background(), triage.LLMAnalysisRequest{Endpoint: "/users"})
				accepted := format == "plain"
				if (err == nil) != accepted || (analysis != nil) != accepted {
					t.Fatalf("accepted=%v analysis=%+v err=%v", accepted, analysis, err)
				}
			})
		}
	}
}
