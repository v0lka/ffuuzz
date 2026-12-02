package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
)

// Capability discovery must remain readable and must never trigger inference.
func TestLLMBackendCapabilities(t *testing.T) {
	ops := operations.NewEphemeral(operations.Config{LLMBackends: []model.LLMBackendInfo{{ID: "default", Enabled: false}, {ID: "studio", Provider: "openai", Model: "openai/gpt-oss-20b", Enabled: true}}, ResolveLLM: func(string) (operations.Analyzer, operations.ReportGenerator, error) {
		t.Fatal("capability read resolved a model")
		return nil, nil, nil
	}})
	defer func() { _ = ops.Close(context.Background()) }()
	s := newTestServer(t, func(cfg *testServerConfig) { cfg.Operations = ops })
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/llm/backends", nil))
	var body struct {
		Backends []model.LLMBackendInfo `json:"backends"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &body) != nil || len(body.Backends) != 2 || !body.Backends[1].Enabled {
		t.Fatal("LLM capability contract changed", w.Code)
	}
	for _, key := range []string{"base_url", "api_key", "timeout"} {
		if strings.Contains(w.Body.String(), key) {
			t.Fatal("capability read disclosed connection settings")
		}
	}
}
