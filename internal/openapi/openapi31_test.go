package openapi

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/replayer"
	"github.com/rs/zerolog"
)

func bodySpec31(schema, mediaFields, contentType string) []byte {
	return []byte(fmt.Sprintf(`{"openapi":"3.1.1","info":{"title":"test","version":"1"},"paths":{"/body":{"post":{"requestBody":{"content":{%q:{"schema":%s%s}}},"responses":{"200":{"description":"ok"}}}}}}`, contentType, schema, mediaFields))
}

func importedBody(t *testing.T, data []byte) model.Exchange {
	t.Helper()
	rows, version, err := ImportContext(context.Background(), data, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if version != "3.1.1" || len(rows) != 1 || len(rows[0].Entries) != 1 {
		t.Fatalf("version=%s rows=%+v", version, rows)
	}
	return rows[0].Entries[0]
}

func TestOpenAPI31GeneratesAndChecks2020Schemas(t *testing.T) {
	for _, tc := range []struct{ name, schema, want string }{
		{"union", `{"type":["string","null"],"examples":["hello"]}`, `"hello"`},
		{"null", `{"type":"null","const":null}`, `null`},
		{"untyped_null", `{"const":null}`, `null`},
		{"tuple", `{"type":"array","prefixItems":[{"type":"string","const":"first"},{"type":"integer","const":9}],"items":false}`, `["first",9]`},
		{"exclusive", `{"type":"integer","exclusiveMinimum":3,"exclusiveMaximum":5}`, `4`},
		{"large_integer", `{"type":"object","properties":{"id":{"const":9007199254740993}}}`, `{"id":9007199254740993}`},
		{"readonly", `{"type":"object","required":["id","label"],"properties":{"id":{"type":"integer","readOnly":true},"label":{"type":"string","const":"x"}}}`, `{"label":"x"}`},
		{"intersection", `{"allOf":[{"type":"object","properties":{"a":{"type":"string"}}},{"type":"object","properties":{"b":{"type":"integer"}}}]}`, `{"a":"a","b":0}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ex := importedBody(t, bodySpec31(tc.schema, "", "application/json"))
			body, _ := base64.StdEncoding.DecodeString(ex.Request.BodyB64)
			if string(body) != tc.want {
				t.Fatalf("body=%s want=%s", body, tc.want)
			}
		})
	}
	for _, schema := range []string{
		`{"type":"integer","const":3,"example":4}`,
		`{"type":"array","prefixItems":[{"const":"first"}],"items":false,"example":["wrong"]}`,
		`{"type":"object","dependentRequired":{"a":["b"]},"example":{"a":1}}`,
		`{"if":{"properties":{"a":{"const":true}},"required":["a"]},"then":{"required":["b"]},"example":{"a":true}}`,
		`{"type":"object","unevaluatedProperties":false,"example":{"a":1}}`,
		`{"type":"string","const":null,"example":"x"}`,
	} {
		if _, _, err := ImportContext(context.Background(), bodySpec31(schema, "", "application/json"), Options{}); err == nil {
			t.Fatalf("weaker validation accepted %s", schema)
		}
	}
}

func TestOpenAPI31RefsAndSiblingsAreValidated(t *testing.T) {
	spec := bodySpec31(`{"$ref":"#/components/schemas/Count","maximum":4}`, `,"example":5`, "application/json")
	var root map[string]any
	if err := json.Unmarshal(spec, &root); err != nil {
		t.Fatal(err)
	}
	root["components"] = map[string]any{"schemas": map[string]any{"Count": map[string]any{"type": "integer", "minimum": 3}}}
	spec, _ = json.Marshal(root)
	if _, _, err := ImportContext(context.Background(), spec, Options{}); err == nil {
		t.Fatal("$ref sibling ignored")
	}
	spec = bytes.ReplaceAll(spec, []byte(`"example":5`), []byte(`"example":4`))
	ex := importedBody(t, spec)
	body, _ := base64.StdEncoding.DecodeString(ex.Request.BodyB64)
	if string(body) != "4" {
		t.Fatalf("body=%s", body)
	}
}

func TestOpenAPI31FormEncodingAndMultipartWire(t *testing.T) {
	for _, tc := range []struct{ name, schema, fields, want string }{
		{"repeated", `{"type":"object","properties":{"tags":{"type":"array","items":{"type":"string"}}}}`, `,"example":{"tags":["a","b&c"]},"encoding":{"tags":{"style":"form","explode":true}}`, `tags=a&tags=b%26c`},
		{"comma", `{"type":"object"}`, `,"example":{"tags":["a","b"]},"encoding":{"tags":{"style":"form","explode":false}}`, `tags=a%2Cb`},
		{"nested_json", `{"type":"object"}`, `,"example":{"meta":{"nested":[1,2]}},"encoding":{"meta":{"contentType":"application/json"}}`, `meta=%7B%22nested%22%3A%5B1%2C2%5D%7D`},
		{"deep_object", `{"type":"object"}`, `,"example":{"meta":{"id":7}},"encoding":{"meta":{"style":"deepObject","explode":true}}`, `meta%5Bid%5D=7`},
		{"explicit_false", `{"type":"object"}`, `,"example":{"tags":["a","b"]},"encoding":{"tags":{"contentType":"application/json","allowReserved":false}}`, `tags=a&tags=b`},
		{"reserved", `{"type":"object"}`, `,"example":{"link":"https://x.test/p?q=a&b=+#[]%20"},"encoding":{"link":{"allowReserved":true}}`, `link=https://x.test/p?q%3Da%26b%3D%2B%23%5B%5D%2520`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ex := importedBody(t, bodySpec31(tc.schema, tc.fields, "application/x-www-form-urlencoded"))
			body, _ := base64.StdEncoding.DecodeString(ex.Request.BodyB64)
			if string(body) != tc.want {
				t.Fatalf("body=%s want=%s", body, tc.want)
			}
			if _, err := url.ParseQuery(string(body)); err != nil {
				t.Fatal(err)
			}
		})
	}
	data := bodySpec31(`{"type":"object","properties":{"files":{"type":"array","items":{"type":"string"}},"meta":{"type":"object"}}}`, `,"example":{"files":["first","second"],"meta":{"id":1}},"encoding":{"files":{"contentType":"application/octet-stream","headers":{"X-Part":{"schema":{"type":"string"},"example":"demo"}}},"meta":{"contentType":"application/json"}}`, "multipart/form-data")
	ex := importedBody(t, data)
	body, _ := base64.StdEncoding.DecodeString(ex.Request.BodyB64)
	_, params, err := mime.ParseMediaType(ex.Request.Headers["Content-Type"][0])
	if err != nil {
		t.Fatal(err)
	}
	r := multipart.NewReader(bytes.NewReader(body), params["boundary"])
	var names, values []string
	for {
		part, err := r.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		value, _ := io.ReadAll(part)
		names, values = append(names, part.FormName()), append(values, string(value))
		if part.FormName() == "files" && (part.FileName() == "" || part.Header.Get("X-Part") != "demo" || part.Header.Get("Content-Type") != "application/octet-stream") {
			t.Fatal(part.Header)
		}
		if part.FormName() == "meta" && part.Header.Get("Content-Type") != "application/json" {
			t.Fatal(part.Header)
		}
	}
	if strings.Join(names, ",") != "files,files,meta" || strings.Join(values, ",") != `first,second,{"id":1}` {
		t.Fatalf("%v %v", names, values)
	}
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if err := req.ParseMultipartForm(1 << 20); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		if len(req.MultipartForm.File["files"]) != 2 || req.FormValue("meta") != `{"id":1}` {
			t.Error("wire content lost")
		}
		calls.Add(1)
	}))
	defer srv.Close()
	result := replayer.New(nil, zerolog.Nop()).ReplayExchange(context.Background(), ex, srv.URL, nil)
	if result.Err != nil || result.StatusCode != 200 || calls.Load() != 1 {
		t.Fatalf("replay=%+v", result)
	}
}

func TestOpenAPIImportBoundsCancellationAndNoSchemaIO(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer srv.Close()
	for _, schema := range []string{
		fmt.Sprintf(`{"$ref":%q}`, srv.URL+"/schema"),
		`{"$ref":"file:///etc/passwd"}`,
		fmt.Sprintf(`{"$schema":%q}`, srv.URL+"/dialect"),
		fmt.Sprintf(`{"$id":%q,"$ref":"#/not-here"}`, srv.URL+"/resource"),
	} {
		if _, _, err := ImportContext(context.Background(), bodySpec31(schema, "", "application/json"), Options{}); err == nil {
			t.Fatalf("unsafe schema accepted: %s", schema)
		}
	}
	if calls.Load() != 0 {
		t.Fatal("schema import performed network I/O")
	}
	// Payload keys named $ref/$schema remain ordinary data.
	importedBody(t, bodySpec31(`{"type":"object"}`, `,"example":{"$ref":"https://example.test","$schema":"custom"}`, "application/json"))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := ImportContext(ctx, bodySpec31(`{}`, "", "application/json"), Options{}); err != context.Canceled {
		t.Fatalf("cancel=%v", err)
	}
	for i := 0; i < cap(importSlots); i++ {
		importSlots <- struct{}{}
	}
	ctx, cancel = context.WithTimeout(context.Background(), 5*time.Millisecond)
	_, _, err := ImportContext(ctx, bodySpec31(`{}`, "", "application/json"), Options{})
	cancel()
	for i := 0; i < cap(importSlots); i++ {
		<-importSlots
	}
	if err != context.DeadlineExceeded {
		t.Fatalf("queued cancellation=%v", err)
	}
	for _, doc := range []string{
		"a: &a {next: *a}",
		"openapi: 3.1.1\nopenapi: 3.1.1",
		strings.Repeat("[", 80) + "0" + strings.Repeat("]", 80),
	} {
		if _, err := Parse([]byte(doc)); err == nil {
			t.Fatal("unbounded or ambiguous input accepted")
		}
	}
	var refs strings.Builder
	refs.WriteString(`{"openapi":"3.1.1","components":{"schemas":{"s0":{"type":"string"}`)
	for i := 1; i <= 20; i++ {
		fmt.Fprintf(&refs, `,"s%d":{"allOf":[{"$ref":"#/components/schemas/s%d"},{"$ref":"#/components/schemas/s%d"}]}`, i, i-1, i-1)
	}
	refs.WriteString(`}}}`)
	if _, err := Parse([]byte(refs.String())); err == nil || !strings.Contains(err.Error(), "budget") {
		t.Fatalf("reference expansion=%v", err)
	}
	// A property or component named "example" is a schema, not payload data.
	malicious := bodySpec31(fmt.Sprintf(`{"type":"object","properties":{"example":{"$ref":%q}}}`, srv.URL+"/schema"), "", "application/json")
	if _, err := Parse(malicious); err == nil {
		t.Fatal("schema named example bypassed reference restriction")
	}
	aliases := "seed: &payload " + strings.Repeat("x", 1<<20) + "\nvalues: [" + strings.Repeat("*payload,", 16) + "]"
	if _, err := Parse([]byte(aliases)); err == nil {
		t.Fatal("alias byte expansion bypassed budget")
	}
}

func TestOpenAPIBodyRejectsOversizeAndHeaderInjection(t *testing.T) {
	for _, fields := range []string{
		`,"example":{"value":"safe"},"encoding":{"value":{"contentType":"text/plain\r\nX-Evil: yes"}}`,
		`,"example":{"value":"safe"},"encoding":{"value":{"headers":{"X-Part":{"schema":{"type":"string"},"example":"safe\r\nX-Evil: yes"}}}}`,
	} {
		if _, _, err := ImportContext(context.Background(), bodySpec31(`{"type":"object"}`, fields, "multipart/form-data"), Options{}); err == nil {
			t.Fatal("MIME header injection accepted")
		}
	}
	for _, ct := range []string{"application/json", "application/x-www-form-urlencoded", "multipart/form-data"} {
		value, _ := json.Marshal(map[string]string{"value": strings.Repeat("x", maxSerializedBody+1)})
		fields := `,"example":` + string(value)
		if _, _, err := ImportContext(context.Background(), bodySpec31(`{"type":"object"}`, fields, ct), Options{}); err == nil {
			t.Fatalf("oversized %s accepted", ct)
		}
	}
}
