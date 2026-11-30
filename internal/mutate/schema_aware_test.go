package mutate

import (
	"encoding/base64"
	"math/rand"
	"mime/multipart"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"ffuuzz/internal/model"
)

func TestSchemaAwareMutatorUsesOpenAPIIntegerHint(t *testing.T) {
	ex := model.Exchange{Request: model.RequestData{
		Method: "GET",
		Path:   "/users/1",
		Query:  "limit=10",
		SchemaHints: []model.ParameterHint{{
			Name: "limit", Location: "query", Type: "integer", OriginalValue: "10",
		}},
	}}
	got := (&SchemaAwareMutator{}).Mutate(ex, rand.New(rand.NewSource(1)), 1)
	if got.Exchange.Request.Query == ex.Request.Query || !strings.Contains(got.Operators[0], "schema:integer_boundary") {
		t.Fatalf("schema-aware integer mutation not applied: %+v", got)
	}
}

func TestSchemaAwareMutatorUsesJSONPointerAndEmailFormat(t *testing.T) {
	body := base64.StdEncoding.EncodeToString([]byte(`{"email":"user@example.com"}`))
	ex := model.Exchange{Request: model.RequestData{
		Method:  "POST",
		Path:    "/users",
		Headers: map[string][]string{"Content-Type": {"application/json"}},
		BodyB64: body,
		SchemaHints: []model.ParameterHint{{
			Name: "email", Location: "body", JSONPointer: "/email", Type: "string", Format: "email", OriginalValue: "user@example.com",
		}},
	}}
	got := (&SchemaAwareMutator{MaxBodyLen: 1 << 20}).Mutate(ex, rand.New(rand.NewSource(2)), 1)
	decoded, err := base64.StdEncoding.DecodeString(got.Exchange.Request.BodyB64)
	if err != nil || !strings.Contains(string(decoded), "example.com") || got.Exchange.Request.BodyB64 == body {
		t.Fatalf("schema-aware body mutation not applied: body=%q err=%v ops=%v", decoded, err, got.Operators)
	}
}

func TestSchemaAwareMutatorUsesMultipartFieldHint(t *testing.T) {
	var raw strings.Builder
	w := multipart.NewWriter(&stringWriter{Builder: &raw})
	if err := w.SetBoundary("ffuuzz-boundary"); err != nil {
		t.Fatal(err)
	}
	part, err := w.CreateFormField("age")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write([]byte("10")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	ex := model.Exchange{Request: model.RequestData{
		Method:  "POST",
		Path:    "/upload",
		Headers: map[string][]string{"Content-Type": {"multipart/form-data; boundary=ffuuzz-boundary"}},
		BodyB64: base64.StdEncoding.EncodeToString([]byte(raw.String())),
		SchemaHints: []model.ParameterHint{{
			Name: "age", Location: "form", Type: "integer", OriginalValue: "10",
		}},
	}}
	got := (&SchemaAwareMutator{MaxBodyLen: 1 << 20}).Mutate(ex, rand.New(rand.NewSource(1)), 1)
	decoded, err := base64.StdEncoding.DecodeString(got.Exchange.Request.BodyB64)
	if err != nil || got.Exchange.Request.BodyB64 == ex.Request.BodyB64 || !strings.Contains(string(decoded), "name=\"age\"") {
		t.Fatalf("schema-aware multipart mutation not applied: body=%q err=%v ops=%v", decoded, err, got.Operators)
	}
}

type stringWriter struct{ Builder *strings.Builder }

func (w *stringWriter) Write(p []byte) (int, error) { return w.Builder.Write(p) }

func TestSchemaAwarePathTargetsParameterInsteadOfServerVersion(t *testing.T) {
	ex := model.Exchange{Request: model.RequestData{Method: "GET", Path: "/v1/users/1", SchemaHints: []model.ParameterHint{{Name: "id", Location: "path", Type: "integer", OriginalValue: "1", PathTemplate: "/users/{id}"}}}}
	for seed := int64(0); seed < 20; seed++ {
		got := (&SchemaAwareMutator{}).Mutate(ex, rand.New(rand.NewSource(seed)), 1)
		if got.Status != MutationApplied || !strings.HasPrefix(got.Exchange.Request.Path, "/v1/users/") || got.Exchange.Request.Path == ex.Request.Path {
			t.Fatalf("parameter boundary edited the server prefix: %+v", got)
		}
	}
}

func TestSchemaAwareMutatesPrimitiveBodyRootAndRecordsIt(t *testing.T) {
	ex := model.Exchange{Request: model.RequestData{Method: "POST", Path: "/value", BodyB64: base64.StdEncoding.EncodeToString([]byte("42")), Headers: map[string][]string{"Content-Type": {"application/json"}}, SchemaHints: []model.ParameterHint{{Name: "body", Location: "body", Type: "integer", OriginalValue: "42"}}}}
	got := (&SchemaAwareMutator{}).Mutate(ex, rand.New(rand.NewSource(1)), 1)
	if got.Status != MutationApplied || got.Exchange.Request.BodyB64 == ex.Request.BodyB64 || len(got.Changes) == 0 || got.Changes[0].Target != "body" {
		t.Fatalf("primitive root cannot be mutated: %+v", got)
	}
	assertMutationEvidence(t, ex, got)
	if r := (&SchemaAwareMutator{}).Mutate(ex, nil, 1); r.Status != MutationSkipped {
		t.Fatal("nil RNG was not handled")
	}
}

func TestSchemaAwareJSONPreservesBytesOutsideHint(t *testing.T) {
	for _, test := range []struct{ name, raw, pointer string }{
		{"object", " \n{ \"count\" : 123456, \"ratio\":1.2300e+02, \"wide\":9007199254740993123, \"literal\":\"\\u0061\" }\t", "/count"},
		{"array_and_escaped_keys", `{"a/b":{"~key":[ {"n":123456} , {"keep":1.00} ]},"keep":-0.0}`, "/a~1b/~0key/0/n"},
		{"root", " \n123456 \t", ""},
		{"empty_key", `{"":123456,"keep":1.00}`, "/"},
	} {
		t.Run(test.name, func(t *testing.T) {
			ex := protocolExchange("application/json", test.raw)
			ex.Request.Headers["Content-Length"] = []string{"999"}
			ex.Request.SchemaHints = []model.ParameterHint{{Name: "count", Location: "body", JSONPointer: test.pointer, Type: "integer", OriginalValue: "123456"}}
			before := model.CloneExchange(ex)
			mutator := &SchemaAwareMutator{}
			got := mutator.Mutate(ex, newRNG(1), 1)
			if got.Status != MutationApplied {
				t.Fatalf("hint was not applied: %+v", got)
			}
			body := protocolBody(t, got.Exchange)
			replacement := resolveRawPointer(t, body, test.pointer)
			if want := strings.Replace(test.raw, "123456", string(replacement), 1); string(body) != want {
				t.Fatalf("unrelated JSON bytes changed: got %q, want %q", body, want)
			}
			if _, exists := got.Exchange.Request.Headers["Content-Length"]; exists {
				t.Fatal("stale body length retained")
			}
			if !reflect.DeepEqual(ex, before) {
				t.Fatal("recorded input was modified")
			}
			assertMutationEvidence(t, ex, got)
			assertReproducible(t, mutator, ex)
		})
	}
}

func TestSchemaAwareJSONSkipsAmbiguousOrMissingPointers(t *testing.T) {
	for _, test := range []struct{ raw, pointer string }{
		{`{"age":10,"age":20}`, "/age"},
		{`{"age":10,"role":"admin","role":"user"}`, "/age"},
		{`{"age":10}`, "/missing"},
		{`{"age":[10]}`, "/age/1"},
		{`{"age":[10]}`, "/age/01"},
		{`{"age":10}`, "age"},
	} {
		ex := protocolExchange("application/json", test.raw)
		ex.Request.SchemaHints = []model.ParameterHint{{Name: "age", Location: "body", JSONPointer: test.pointer, Type: "integer", OriginalValue: "10"}}
		got := (&SchemaAwareMutator{}).Mutate(ex, newRNG(1), 1)
		if got.Status != MutationNoOp || !reflect.DeepEqual(got.Exchange, ex) || len(got.Changes) != 0 || len(got.Operators) != 0 {
			t.Fatalf("ambiguous/missing target changed: %s %s %+v", test.raw, test.pointer, got)
		}
	}
}

func TestSchemaAwareParametersPreserveWireAndRepeatedOccurrences(t *testing.T) {
	const raw = "z=%2f&flag&%6cimit=10&limit=20&&keep=a%20b&z=%2F"
	for _, location := range []string{"query", "form"} {
		t.Run(location, func(t *testing.T) {
			ex := protocolExchange("application/x-www-form-urlencoded", raw)
			if location == "query" {
				ex.Request.Query, ex.Request.BodyB64 = raw, ""
			}
			ex.Request.SchemaHints = []model.ParameterHint{{Name: "limit", Location: location, Type: "integer", OriginalValue: "10"}}
			before := model.CloneExchange(ex)
			mutator := &SchemaAwareMutator{}
			got := mutator.Mutate(ex, newRNG(1), 1)
			if got.Status != MutationApplied {
				t.Fatalf("hint was not applied: %+v", got)
			}
			wire := got.Exchange.Request.Query
			if location == "form" {
				wire = string(protocolBody(t, got.Exchange))
			}
			values, err := url.ParseQuery(wire)
			if err != nil || len(values["limit"]) != 2 || values["limit"][1] != "20" {
				t.Fatalf("repeated occurrence lost: %q %v", wire, err)
			}
			if want := strings.Replace(raw, "%6cimit=10", "%6cimit="+url.QueryEscape(values.Get("limit")), 1); wire != want {
				t.Fatalf("unrelated parameter bytes changed: got %q, want %q", wire, want)
			}
			if !reflect.DeepEqual(ex, before) {
				t.Fatal("recorded parameters were modified")
			}
			assertMutationEvidence(t, ex, got)
			assertReproducible(t, mutator, ex)
		})
	}
}

func TestSchemaAwareParametersSkipAmbiguityAndPreserveRequiredAddition(t *testing.T) {
	for _, location := range []string{"query", "form"} {
		for _, raw := range []string{"limit=10&limit=10&flag", "limit=20&flag", "limit=10&bad=%ZZ"} {
			ex := protocolExchange("application/x-www-form-urlencoded", raw)
			if location == "query" {
				ex.Request.Query, ex.Request.BodyB64 = raw, ""
			}
			ex.Request.SchemaHints = []model.ParameterHint{{Name: "limit", Location: location, Type: "integer", OriginalValue: "10", Required: true}}
			got := (&SchemaAwareMutator{}).Mutate(ex, newRNG(1), 1)
			if got.Status != MutationNoOp || !reflect.DeepEqual(got.Exchange, ex) {
				t.Fatalf("ambiguous/invalid %s parameters changed: %q %+v", location, raw, got)
			}
		}
	}
	ex := protocolExchange("text/plain", "")
	ex.Request.Query = "z=%2f&flag"
	ex.Request.SchemaHints = []model.ParameterHint{{Name: "limit", Location: "query", Type: "integer", Required: true}}
	got := (&SchemaAwareMutator{}).Mutate(ex, newRNG(1), 1)
	if got.Status != MutationApplied || !strings.HasPrefix(got.Exchange.Request.Query, "z=%2f&flag&limit=") {
		t.Fatalf("required addition changed existing bytes: %+v", got)
	}
	ex = protocolExchange("application/x-www-form-urlencoded", "z=%2f&flag")
	ex.Request.SchemaHints = []model.ParameterHint{{Name: "limit", Location: "form", Type: "integer"}}
	got = (&SchemaAwareMutator{}).Mutate(ex, newRNG(1), 1)
	if got.Status != MutationApplied || !strings.HasPrefix(string(protocolBody(t, got.Exchange)), "z=%2f&flag&limit=") {
		t.Fatalf("optional form addition changed existing bytes: %+v", got)
	}
}

func TestSchemaAwarePreservesInputWhenReplacementExceedsBodyBudget(t *testing.T) {
	for _, location := range []string{"body", "form"} {
		raw, contentType := `{"value":"x"}`, "application/json"
		if location == "form" {
			raw, contentType = "value=x&flag", "application/x-www-form-urlencoded"
		}
		ex := protocolExchange(contentType, raw)
		length := uint64(len(raw))
		ex.Request.SchemaHints = []model.ParameterHint{{Name: "value", Location: location, JSONPointer: "/value", Type: "string", OriginalValue: "x", MaxLength: &length}}
		got := (&SchemaAwareMutator{MaxBodyLen: len(raw)}).Mutate(ex, newRNG(1), 1)
		if got.Status != MutationNoOp || !reflect.DeepEqual(got.Exchange, ex) {
			t.Fatalf("oversized %s mutation escaped budget: %+v", location, got)
		}
	}
}

func TestSchemaAwareQueryJSONContentPreservesWire(t *testing.T) {
	for _, contentType := range []string{"application/json", "application/example+json; charset=utf-8"} {
		for _, recorded := range []string{`"original"`, `"origi\u006eal"`} {
			target := "%66ilter=" + url.QueryEscape(recorded)
			raw := "z=%2f&flag&" + target + "&filter=%22other%22&&keep=a%20b"
			ex := protocolExchange("text/plain", "")
			ex.Request.Query = raw
			ex.Request.SchemaHints = []model.ParameterHint{{Name: "filter", Location: "query", Type: "string", Enum: []string{"original"}, OriginalValue: "original", ContentType: contentType}}
			got := (&SchemaAwareMutator{}).Mutate(ex, newRNG(4), 1)
			values, err := url.ParseQuery(got.Exchange.Request.Query)
			if got.Status != MutationApplied || err != nil || len(values["filter"]) != 2 || values["filter"][0] != `"__ffuuzz_invalid_enum__"` || values["filter"][1] != `"other"` {
				t.Fatalf("JSON-content hint not applied to its recorded occurrence: %+v %v", got, err)
			}
			want := strings.Replace(raw, target, "%66ilter="+url.QueryEscape(values["filter"][0]), 1)
			if got.Exchange.Request.Query != want || ex.Request.Query != raw {
				t.Fatalf("JSON-content mutation normalized query: got %q, want %q", got.Exchange.Request.Query, want)
			}
			assertMutationEvidence(t, ex, got)
		}
	}
}
