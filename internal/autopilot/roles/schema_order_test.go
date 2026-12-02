package roles

import (
	"encoding/json"
	"strings"
	"testing"

	spark "github.com/v0lka/sp4rk/llm"
)

func TestClosedSchemaOrderSurvivesCompilationAndProviderSanitizing(t *testing.T) {
	raw := []byte(`{"type":"object","properties":{"role":{"type":"string","enum":["triage"]},"id":{"type":"string"}},"required":["role","id"],"additionalProperties":false}`)
	compiled, wire, err := CompileToolSchema(raw)
	if err != nil {
		t.Fatal(err)
	}
	for _, candidate := range []json.RawMessage{wire, spark.SanitizeSchemaForOpenAINonStrict(wire)} {
		var object struct{ Properties json.RawMessage }
		if json.Unmarshal(candidate, &object) != nil || strings.Index(string(object.Properties), `"role"`) >= strings.Index(string(object.Properties), `"id"`) {
			t.Fatal("closed native schema lost its declared role-first order")
		}
		provider, _, err := CompileToolSchema(candidate)
		if err != nil {
			t.Fatal(err)
		}
		for _, example := range []string{`{"role":"triage","id":"owned"}`, `{"role":"recon","id":"owned"}`, `{"role":"triage","id":"owned","extra":true}`, `{"role":"triage"}`} {
			value, err := ParseToolJSON([]byte(example))
			if err != nil || (compiled.Validate(value) == nil) != (provider.Validate(value) == nil) {
				t.Fatal("preserving order changed admission")
			}
		}
	}
}

func TestOpenSchemaStillClosedBeforeNativeRendering(t *testing.T) {
	_, wire, err := CompileToolSchema([]byte(`{"type":"object","properties":{"input":{"type":"object","properties":{"role":{"type":"string"}}}},"required":["input"]}`))
	if err != nil {
		t.Fatal(err)
	}
	closed, _, err := CompileToolSchema(wire)
	if err != nil {
		t.Fatal(err)
	}
	for _, example := range []string{`{"input":{"role":"triage","extra":true}}`, `{"input":{},"extra":true}`} {
		value, err := ParseToolJSON([]byte(example))
		if err != nil || closed.Validate(value) == nil {
			t.Fatal("schema normalization admitted additional fields")
		}
	}
}
