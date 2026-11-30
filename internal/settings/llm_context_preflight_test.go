package settings

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ffuuzz/internal/config"
)

func TestLLMContextPreflightSavedSettingAndRuntime(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	service := New(path, config.DefaultConfig())
	view, err := service.Read(context.Background())
	if err != nil || view.LLM.ContextPreflight != "estimate" {
		t.Fatal("estimated preflight default is unavailable", err)
	}
	mode := "llama_cpp"
	if err := service.Save(context.Background(), Update{ExpectedRevision: &view.Revision, LLM: &LLMUpdate{ContextPreflight: &mode}}); err != nil {
		t.Fatal(err)
	}
	view, err = service.Read(context.Background())
	if err != nil || view.LLM.ContextPreflight != mode {
		t.Fatal("preflight opt-in did not round trip", err)
	}
	data, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(data), "FFUUZZ_LLM_CONTEXT_PREFLIGHT=llama_cpp") {
		t.Fatal("preflight was not saved to its catalogued setting", err)
	}
	runtime, err := service.Runtime(context.Background())
	if err != nil || !runtime.RestartRequired || runtime.Fields["llm.context_preflight"].Effective != "estimate" {
		t.Fatal("saved edit changed the active preflight mode", err)
	}
	for _, reset := range []string{"", "estimate"} {
		if err := service.Save(context.Background(), Update{LLM: &LLMUpdate{ContextPreflight: &reset}}); err != nil {
			t.Fatal(err)
		}
		view, err = service.Read(context.Background())
		if err != nil || view.LLM.ContextPreflight != "estimate" {
			t.Fatal("explicit default reset failed", err)
		}
	}
}

func TestLLMContextPreflightInvalidUpdateIsAtomic(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	const initial = "# Preserve this connection\nFFUUZZ_LLM_MODEL=fixture\nFFUUZZ_WORKERS=8\n"
	if err := os.WriteFile(path, []byte(initial), 0600); err != nil {
		t.Fatal(err)
	}
	service := New(path, config.DefaultConfig())
	for _, mode := range []string{"PRIVATE_INVALID_MODE", "LLAMA_CPP", "llama_cpp "} {
		workers := 16
		err := service.Save(context.Background(), Update{Workers: &workers, LLM: &LLMUpdate{ContextPreflight: &mode}})
		var validation *ValidationError
		if !errors.As(err, &validation) || len(validation.Fields) != 1 || validation.Fields[0].Field != "llm.context_preflight" || strings.Contains(err.Error(), "PRIVATE_") {
			t.Fatal("preflight update lacked safe field validation", err)
		}
		data, err := os.ReadFile(path)
		if err != nil || string(data) != initial {
			t.Fatal("invalid preflight update partially changed the file", err)
		}
	}
}
