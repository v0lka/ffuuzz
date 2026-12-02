package logging

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestNew_DefaultWriter(t *testing.T) {
	logger := New(nil)
	// Should not panic
	logger.Info().Msg("test")
}

func TestNew_CustomWriter(t *testing.T) {
	var buf bytes.Buffer
	logger := New(&buf)
	logger.Info().Msg("hello")

	if buf.Len() == 0 {
		t.Fatal("expected output written to custom writer")
	}

	var entry map[string]interface{}
	if err := json.Unmarshal(buf.Bytes(), &entry); err != nil {
		t.Fatalf("output is not valid JSON: %v", err)
	}
	if entry["message"] != "hello" {
		t.Errorf("message = %q, want %q", entry["message"], "hello")
	}
	if _, ok := entry["time"]; !ok {
		t.Error("expected timestamp field")
	}
}
