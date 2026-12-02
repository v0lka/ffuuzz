package openapi

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
)

func specWithBody(schema string) []byte {
	return []byte(`{"openapi":"3.0.3","info":{"title":"test","version":"1"},"servers":[{"url":"https://example.test"}],"paths":{"/test":{"post":{"requestBody":{"content":{"application/json":{"schema":` + schema + `}}},"responses":{"200":{"description":"ok"}}}}}}`)
}

func TestGeneratedNumericBoundariesAreSchemaValid(t *testing.T) {
	for _, schema := range []string{
		`{"type":"integer","minimum":1,"exclusiveMinimum":true,"maximum":5}`,
		`{"type":"integer","minimum":-20,"maximum":-5,"multipleOf":3}`,
		`{"type":"number","minimum":1,"exclusiveMinimum":true,"maximum":2}`,
		`{"type":"integer","maximum":-1,"exclusiveMaximum":true}`,
		`{"type":"number","maximum":0,"exclusiveMaximum":true}`,
		`{"type":"array","minItems":3,"maxItems":4,"items":{"type":"integer","minimum":1}}`,
	} {
		spec := specWithBody(schema)
		parsed, err := Parse(spec)
		if err != nil {
			t.Fatal(err)
		}
		sessions, err := GenerateSeeds(parsed, spec, Options{})
		if err != nil {
			t.Fatal(err)
		}
		body, _ := base64.StdEncoding.DecodeString(sessions[0].Entries[0].Request.BodyB64)
		var value any
		if err = json.Unmarshal(body, &value); err != nil {
			t.Fatal(err)
		}
		reqSchema := parsed.Document.Paths.Value("/test").Post.RequestBody.Value.Content["application/json"].Schema.Value
		if err = reqSchema.VisitJSON(value); err != nil {
			t.Fatalf("invalid generated seed %s: %v", body, err)
		}
	}
}

func TestGeneratedBodyAndHintsHandleRecursiveSchemas(t *testing.T) {
	for _, required := range []bool{false, true} {
		requiredField := ""
		if required {
			requiredField = `,"required":["next"]`
		}
		spec := []byte(`{"openapi":"3.0.3","info":{"title":"test","version":"1"},"components":{"schemas":{"Node":{"type":"object","properties":{"name":{"type":"string"},"next":{"$ref":"#/components/schemas/Node"}}` + requiredField + `}}},"paths":{"/test":{"post":{"requestBody":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/Node"}}}},"responses":{"200":{"description":"ok"}}}}}}`)
		parsed, err := Parse(spec)
		if err != nil {
			t.Fatal(err)
		}
		sessions, err := GenerateSeeds(parsed, spec, Options{})
		if required && err == nil {
			t.Fatal("infinite required recursion silently generated invalid request")
		}
		if !required && (err != nil || len(sessions) != 1 || len(sessions[0].Entries[0].Request.SchemaHints) == 0) {
			t.Fatalf("optional recursion failed: %v", err)
		}
	}
}

func TestSeedBudgetRejectsExpandingAndInvalidSchemas(t *testing.T) {
	leaf := `{"type":"string","minLength":1024}`
	for i := 0; i < 3; i++ {
		leaf = `{"type":"array","minItems":100,"items":` + leaf + `}`
	}
	for _, schema := range []string{leaf, `{"type":"string","minLength":999999999}`, `{"type":"string","pattern":"^xyz$"}`} {
		spec := specWithBody(schema)
		parsed, err := Parse(spec)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = GenerateSeeds(parsed, spec, Options{}); err == nil {
			t.Fatal("oversized or invalid seed was accepted")
		}
	}
}

func TestExternalReferencesNeverFetchContent(t *testing.T) {
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(`{"type":"string"}`))
	}))
	defer server.Close()
	for _, ref := range []string{server.URL + "/schema", "file:///etc/passwd"} {
		spec := specWithBody(`{"$ref":"` + ref + `"}`)
		if _, err := Parse(spec); err == nil {
			t.Fatal("external reference was accepted")
		}
	}
	if calls.Load() != 0 {
		t.Fatal("import performed network access")
	}
}

func TestArrayObjectAndPathParameterSerialization(t *testing.T) {
	spec := []byte(`openapi: 3.0.3
info: {title: test, version: "1"}
servers: [{url: https://example.test/base}]
paths:
  /users/{ids}:
    get:
      parameters:
        - name: ids
          in: path
          required: true
          style: matrix
          explode: true
          schema: {type: array, items: {type: integer}}
          example: [1, 2]
        - name: filter
          in: query
          style: deepObject
          explode: true
          schema: {type: object, properties: {name: {type: string}}}
          example: {name: "a/b ?"}
        - name: tags
          in: query
          explode: true
          schema: {type: array, items: {type: string}}
          example: [one, two]
      responses: {"200": {description: ok}}
`)
	parsed, err := Parse(spec)
	if err != nil {
		t.Fatal(err)
	}
	sessions, err := GenerateSeeds(parsed, spec, Options{})
	if err != nil {
		t.Fatal(err)
	}
	req := sessions[0].Entries[0].Request
	if req.Path != "/base/users/;ids=1;ids=2" {
		t.Fatal(req.Path)
	}
	query, err := url.ParseQuery(req.Query)
	if err != nil {
		t.Fatal(err)
	}
	if len(query["tags"]) != 2 || query.Get("filter[name]") != "a/b ?" || strings.Contains(req.Query, "%5B%22") {
		t.Fatal(req.Query)
	}
}

func TestMultipartSeedIncludesBinaryFile(t *testing.T) {
	spec := []byte(`openapi: 3.0.3
info: {title: test, version: "1"}
paths:
  /upload:
    post:
      requestBody:
        content:
          multipart/form-data:
            schema:
              type: object
              properties:
                file: {type: string, format: binary}
      responses: {"200": {description: ok}}
`)
	parsed, err := Parse(spec)
	if err != nil {
		t.Fatal(err)
	}
	sessions, err := GenerateSeeds(parsed, spec, Options{})
	if err != nil {
		t.Fatal(err)
	}
	req := sessions[0].Entries[0].Request
	body, _ := base64.StdEncoding.DecodeString(req.BodyB64)
	_, params, err := mime.ParseMediaType(req.Headers["Content-Type"][0])
	if err != nil {
		t.Fatal(err)
	}
	part, err := multipart.NewReader(bytes.NewReader(body), params["boundary"]).NextPart()
	if err != nil {
		t.Fatal(err)
	}
	if part.FormName() != "file" || part.FileName() != "file.bin" || part.Header.Get("Content-Type") != "application/octet-stream" {
		t.Fatal("binary schema generated an ordinary form field")
	}
}
