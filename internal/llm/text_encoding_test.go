package llm

import (
	"bytes"
	"testing"
)

func TestTextEnvelopeRejectsInvalidUTF8BeforeDecoding(t *testing.T) {
	valid := []byte(`{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"Text: � Привет\n"}}]}`)
	if text, ok := sdkTextEnvelope(valid); !ok || text != "Text: � Привет\n" {
		t.Fatal("valid Unicode changed", text, ok)
	}
	invalid := bytes.Replace(valid, []byte("�"), []byte{0xff}, 1)
	if text, ok := sdkTextEnvelope(invalid); ok || text != "" {
		t.Fatal("damaged UTF-8 was silently repaired", text, ok)
	}
}
