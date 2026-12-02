package llm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"ffuuzz/internal/config"
	"ffuuzz/internal/triage"
	"github.com/rs/zerolog"
)

// Compatibility recognizes two exact final headers, never a prose/JSON search.
func TestPromptOnlyJSONFinalEnvelope(t *testing.T) {
	for _, tc := range []struct {
		name, format, content string
		valid                 bool
	}{
		{"plain", "text", validAnalysis, true},
		{"final_lower", "text", "<|channel|>final <|constrain|>json<|message|>" + validAnalysis, true},
		{"final_upper", "text", "<|channel|>final <|constrain|>JSON<|message|>" + validAnalysis, true},
		{"reasoning", "text", "<|channel|>analysis<|message|>private reasoning<|channel|>final <|constrain|>json<|message|>" + validAnalysis, false},
		{"tool_channel", "text", "<|channel|>commentary to=tool <|constrain|>json<|message|>" + validAnalysis, false},
		{"preamble", "text", "Here is the result: " + validAnalysis, false},
		{"trailing_token", "text", "<|channel|>final <|constrain|>json<|message|>" + validAnalysis + "<|end|>", false},
		{"invalid_root", "text", "<|channel|>final <|constrain|>json<|message|>{\"root_cause\":{}}", false},
		{"schema_mode", "json_schema", "<|channel|>final <|constrain|>json<|message|>" + validAnalysis, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(providerEnvelope("openai", tc.content, "stop"))
			}))
			defer server.Close()
			p, err := NewProvider(config.LLMConfig{Enabled: true, Provider: "openai", Model: "fixture", APIKey: "fixture", BaseURL: server.URL, ResponseFormat: tc.format, Timeout: time.Second}, zerolog.Nop())
			if err != nil {
				t.Fatal(err)
			}
			result, err := p.AnalyzeFinding(context.Background(), triage.LLMAnalysisRequest{})
			if (err == nil) != tc.valid || (result != nil) != tc.valid {
				t.Fatal("final envelope policy mismatch", err)
			}
		})
	}
}
