package openapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/rand"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"ffuuzz/internal/model"
	"ffuuzz/internal/mutate"
)

// Content parameters retain JSON types and URI escaping after mutation.
func TestOpenAPIContentParameterMutationKeepsWireEncoding(t *testing.T) {
	for _, location := range []string{"query", "path", "cookie", "header"} {
		t.Run(location, func(t *testing.T) {
			path, required := "/test", ""
			if location == "path" {
				path, required = "/test/{id}", `,"required":true`
			}
			parameter := fmt.Sprintf(`{"name":"id","in":%q%s,"content":{"Application/JSON; charset=utf-8":{"schema":{"type":"string","enum":["original"]},"example":"original"}}}`, location, required)
			ex := wireSeed(t, parameterDocument("3.1.1", parameter, path), "").Entries[0]
			changed := (&mutate.SchemaAwareMutator{}).Mutate(ex, rand.New(rand.NewSource(1)), 1)
			if changed.Status != mutate.MutationApplied {
				t.Fatal(changed)
			}
			var text string
			switch location {
			case "query":
				values, _ := url.ParseQuery(changed.Exchange.Request.Query)
				text = values.Get("id")
			case "path":
				text, _ = url.PathUnescape(strings.TrimPrefix(changed.Exchange.Request.Path, "/test/"))
			case "cookie":
				raw := changed.Exchange.Request.Headers["Cookie"][0]
				text, _ = url.PathUnescape(strings.TrimPrefix(raw, "id="))
				if strings.Contains(raw, `"`) || strings.Contains(raw, ";") {
					t.Fatal("cookie lost URI framing", raw)
				}
			case "header":
				text = changed.Exchange.Request.Headers["id"][0]
			}
			var decoded string
			if err := json.Unmarshal([]byte(text), &decoded); err != nil || decoded != "__ffuuzz_invalid_enum__" {
				t.Fatal("parameter lost JSON string type", text, err)
			}
		})
	}
}

func TestOpenAPICookieObjectHintsReplaceExistingFields(t *testing.T) {
	parameter := `{"name":"filter","in":"cookie","style":"form","explode":true,"schema":{"type":"object","properties":{"age":{"type":"integer","minimum":1,"maximum":10}}},"example":{"age":5}}`
	ex := wireSeed(t, parameterDocument("3.1.1", parameter, "/test"), "").Entries[0]
	if len(ex.Request.SchemaHints) != 1 || ex.Request.SchemaHints[0].Name != "age" {
		t.Fatal(ex.Request.SchemaHints)
	}
	changed := (&mutate.SchemaAwareMutator{}).Mutate(ex, rand.New(rand.NewSource(4)), 1)
	raw := changed.Exchange.Request.Headers["Cookie"][0]
	if changed.Status != mutate.MutationApplied || !strings.HasPrefix(raw, "age=") || strings.Contains(raw, "filter=") || raw == "age=5" {
		t.Fatal("mutated a synthetic cookie field", raw)
	}
}

func parameterDocument(version, parameter, requestPath string) []byte {
	return []byte(fmt.Sprintf(`{"openapi":%q,"info":{"title":"wire","version":"1"},"paths":{%q:{"get":{"parameters":[%s],"responses":{"200":{"description":"ok"}}}}}}`, version, requestPath, parameter))
}

func wireSeed(t *testing.T, data []byte, base string) model.RecordingSession {
	t.Helper()
	rows, _, err := ImportContext(context.Background(), data, Options{BaseURL: base})
	if err != nil || len(rows) != 1 || len(rows[0].Entries) != 1 {
		t.Fatalf("seed generation: %v", err)
	}
	return rows[0]
}

// These wire strings distinguish data commas from style delimiters.
func TestOpenAPIQuerySerializationPreservesAtoms(t *testing.T) {
	for _, version := range []string{"3.0.3", "3.1.1"} {
		for _, tc := range []struct{ name, parameter, want string }{
			{"scalar", `{"name":"id","in":"query","schema":{"type":"string"},"example":"a/b ?+#&=;%"}`, `id=a%2Fb%20%3F%2B%23%26%3D%3B%25`},
			{"reserved", `{"name":"id","in":"query","allowReserved":true,"schema":{"type":"string"},"example":"a/b ?+#&=;%"}`, `id=a/b%20?%2B%23%26%3D%3B%25`},
			{"csv", `{"name":"id","in":"query","explode":false,"schema":{"type":"array","items":{"type":"string"}},"example":["a,b","c/d"]}`, `id=a%2Cb,c%2Fd`},
			{"repeat", `{"name":"id","in":"query","schema":{"type":"array","items":{"type":"string"}},"example":["a,b","c/d"]}`, `id=a%2Cb&id=c%2Fd`},
			{"space", `{"name":"id","in":"query","style":"spaceDelimited","explode":false,"schema":{"type":"array","items":{"type":"string"}},"example":["a b","c/d"]}`, `id=a%20b%20c%2Fd`},
			{"pipe", `{"name":"id","in":"query","style":"pipeDelimited","explode":false,"schema":{"type":"array","items":{"type":"string"}},"example":["a|b","c/d"]}`, `id=a%7Cb%7Cc%2Fd`},
			{"deep", `{"name":"filter","in":"query","style":"deepObject","explode":true,"schema":{"type":"object","properties":{"age":{"type":"integer"}}},"example":{"age":7}}`, `filter%5Bage%5D=7`},
			{"object", `{"name":"filter","in":"query","explode":false,"schema":{"type":"object"},"example":{"a":"b,c","d":"e/f"}}`, `filter=a,b%2Cc,d,e%2Ff`},
			{"json_string", `{"name":"id","in":"query","content":{"application/json":{"schema":{"type":"string","default":"schema"},"example":"media"}}}`, `id=%22media%22`},
			{"json_integer", `{"name":"id","in":"query","content":{"application/json":{"schema":{"type":"integer"},"examples":{"big":{"value":9007199254740993}}}}}`, `id=9007199254740993`},
		} {
			t.Run(version+"/"+tc.name, func(t *testing.T) {
				seed := wireSeed(t, parameterDocument(version, tc.parameter, "/test"), "")
				if got := seed.Entries[0].Request.Query; got != tc.want {
					t.Fatalf("query=%q want %q", got, tc.want)
				}
			})
		}
	}
}

// Schema-aware mutations must replace the parameter while retaining its style.
func TestOpenAPIPathStylesSurviveSchemaAwareMutation(t *testing.T) {
	for _, style := range []string{"simple", "label", "matrix"} {
		t.Run(style, func(t *testing.T) {
			parameter := fmt.Sprintf(`{"name":"id","in":"path","required":true,"style":%q,"schema":{"type":"integer","minimum":1,"maximum":10},"example":5}`, style)
			row := wireSeed(t, parameterDocument("3.1.1", parameter, "/users/{id}"), "https://example.test/v1")
			ex := row.Entries[0]
			original := model.CloneExchange(ex)
			h := ex.Request.SchemaHints[0]
			if h.PathStyle != style || h.SerializedValue == "" {
				t.Fatal("missing wire hint", h)
			}
			m := &mutate.SchemaAwareMutator{}
			var changed mutate.MutationResult
			for seed := int64(0); seed < 32; seed++ {
				changed = m.Mutate(ex, rand.New(rand.NewSource(seed)), 1)
				if changed.Status == mutate.MutationApplied {
					break
				}
			}
			if changed.Status != mutate.MutationApplied {
				t.Fatal("parameter was not applicable", changed.Status)
			}
			prefix := "/v1/users/"
			if style == "label" {
				prefix += "."
			}
			if style == "matrix" {
				prefix += ";id="
			}
			if !strings.HasPrefix(changed.Exchange.Request.Path, prefix) || changed.Exchange.Request.Path == ex.Request.Path {
				t.Fatal("style framing lost", changed.Exchange.Request.Path)
			}
			if !reflect.DeepEqual(ex, original) {
				t.Fatal("source seed changed")
			}
		})
	}
}

func TestOpenAPIDeepObjectHintMutatesTheActualLeaf(t *testing.T) {
	parameter := `{"name":"filter","in":"query","style":"deepObject","explode":true,"schema":{"type":"object","properties":{"age":{"type":"integer","minimum":1,"maximum":10}}},"example":{"age":5}}`
	row := wireSeed(t, parameterDocument("3.1.1", parameter, "/test"), "")
	ex := row.Entries[0]
	if len(ex.Request.SchemaHints) != 1 || ex.Request.SchemaHints[0].Name != "filter[age]" || ex.Request.SchemaHints[0].Type != "integer" {
		t.Fatal(ex.Request.SchemaHints)
	}
	m := &mutate.SchemaAwareMutator{}
	changed := m.Mutate(ex, rand.New(rand.NewSource(4)), 1)
	values, err := url.ParseQuery(changed.Exchange.Request.Query)
	if err != nil || changed.Status != mutate.MutationApplied || values.Get("filter[age]") == "5" || values.Get("filter") != "" {
		t.Fatal(changed, err)
	}
}

func TestOpenAPIIdentityUsesWireContentWithoutGeneratedClocks(t *testing.T) {
	data := parameterDocument("3.1.1", `{"name":"id","in":"query","schema":{"type":"integer"},"example":5}`, "/test")
	first := wireSeed(t, data, "https://example.test/tenant/123")
	second := wireSeed(t, data, "https://example.test/tenant/456")
	if first.Target.Path != second.Target.Path {
		t.Fatal("fixture needs matching normalized paths")
	}
	if first.ID == second.ID {
		t.Fatal("different actual requests reused the same session ID")
	}
	repeat := wireSeed(t, data, "https://example.test/tenant/123")
	if repeat.ID != first.ID {
		t.Fatal("generated clocks changed repeat import identity")
	}
}

func TestOpenAPIRejectsAmbiguousVersionsAndInvalidHeaders(t *testing.T) {
	for _, parameter := range []string{
		`{"name":"X-Test","in":"header","schema":{"type":"string"},"example":"safe\r\nInjected: yes"}`,
		`{"name":"Bad Header","in":"header","schema":{"type":"string"},"example":"safe"}`,
	} {
		if _, _, err := ImportContext(context.Background(), parameterDocument("3.1.1", parameter, "/test"), Options{}); err == nil {
			t.Fatal("invalid request header accepted")
		}
	}
	for _, data := range []string{
		`{"swagger":"2.1","info":{"title":"bad","version":"1"},"paths":{}}`,
		`{"swagger":"2.0","openapi":"3.1.1","info":{"title":"bad","version":"1"},"paths":{}}`,
	} {
		if _, err := Parse([]byte(data)); err == nil {
			t.Fatal("ambiguous or unsupported version accepted")
		}
	}
}

// Named examples and reference targets retain integers beyond float64 precision.
func TestOpenAPINamedBodyExampleKeepsExactNumbers(t *testing.T) {
	data := bodySpec31(`{"type":"object","properties":{"id":{"type":"integer"}}}`, `,"examples":{"big":{"value":{"id":9007199254740993}}}`, "application/json")
	row := wireSeed(t, data, "")
	body, _ := base64.StdEncoding.DecodeString(row.Entries[0].Request.BodyB64)
	if string(body) != `{"id":9007199254740993}` {
		t.Fatal("body example rounded", string(body))
	}
}

// An explicit null is data, not a request to generate the other union branch.
func TestOpenAPINullExamplesSkipUnnecessarySeedGeneration(t *testing.T) {
	schema := `{"type":["string","null"],"minLength":1048577}`
	parameter := `{"name":"id","in":"query","content":{"application/json":{"schema":` + schema + `,"example":null}}}`
	row := wireSeed(t, parameterDocument("3.1.1", parameter, "/test"), "")
	if row.Entries[0].Request.Query != "id=null" {
		t.Fatal("literal parameter null was replaced", row.Entries[0].Request.Query)
	}
	// Local named examples must survive the SDK's nil/presence ambiguity too.
	parameter = `{"name":"id","in":"query","content":{"application/json":{"schema":` + schema + `,"examples":{"empty":{"$ref":"#/components/examples/Empty"}}}}}`
	data := parameterDocument("3.1.1", parameter, "/test")
	data = []byte(strings.TrimSuffix(string(data), "}") + `,"components":{"examples":{"Empty":{"value":null}}}}`)
	row = wireSeed(t, data, "")
	if row.Entries[0].Request.Query != "id=null" {
		t.Fatal("referenced parameter null was replaced", row.Entries[0].Request.Query)
	}
	row = wireSeed(t, bodySpec31(schema, `,"examples":{"empty":{"value":null}}`, "application/json"), "")
	body, _ := base64.StdEncoding.DecodeString(row.Entries[0].Request.BodyB64)
	if string(body) != "null" {
		t.Fatal("literal body null was replaced", string(body))
	}
	data = bodySpec31(schema, `,"examples":{"ambiguous":{"value":null,"externalValue":"https://example.test/never-fetch"}}`, "application/json")
	if _, _, err := ImportContext(context.Background(), data, Options{}); err == nil {
		t.Fatal("ambiguous null/external example accepted")
	}
}
