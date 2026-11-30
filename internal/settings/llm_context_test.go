package settings

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ffuuzz/internal/config"
)

func TestLLMContextSavedSettingDoesNotChangeActiveRuntime(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	active := config.DefaultConfig()
	service := New(path, active)
	view, err := service.Read(context.Background())
	if err != nil || view.LLM.ContextTokens != 8192 {
		t.Fatal("saved context default is unavailable", view, err)
	}
	limit := 16384
	if err := service.Save(context.Background(), Update{ExpectedRevision: &view.Revision, LLM: &LLMUpdate{ContextTokens: &limit}}); err != nil {
		t.Fatal(err)
	}
	view, err = service.Read(context.Background())
	if err != nil || view.LLM.ContextTokens != limit {
		t.Fatal("saved context did not round trip", view, err)
	}
	data, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(data), "FFUUZZ_LLM_CONTEXT_TOKENS=16384") {
		t.Fatal("saved context was not written to the catalogued setting", string(data), err)
	}
	runtime, err := service.Runtime(context.Background())
	if err != nil || !runtime.RestartRequired || runtime.Fields["llm.context_tokens"].Effective != "8192" {
		t.Fatal("saved context edit falsely changed the active model window", runtime, err)
	}
}
