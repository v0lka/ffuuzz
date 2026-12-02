package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math/rand"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ffuuzz/internal/model"
	"ffuuzz/internal/mutate"
	"ffuuzz/internal/replayer"
	"github.com/rs/zerolog"
)

const apiHAR = `{"log":{"version":"1.2","entries":[
{"startedDateTime":"2026-01-01T00:00:00Z","request":{"method":"POST","url":"http://example.test/a%2Fb%3Fc?q=1&q=2","headers":[{"name":"X-Test","value":"one"},{"name":"X-Test","value":"two"}],"postData":{"mimeType":"application/json","text":"{\"age\":1}"}},"response":{"status":201,"content":{"text":"AP8=","encoding":"base64"}},"time":12},
{"startedDateTime":"2026-01-01T00:00:01Z","request":{"method":"GET","url":"http://example.test/health"},"response":{"status":200}},
{"startedDateTime":"2026-01-01T00:00:02Z","request":{"method":"GET","url":"http://example.test/app.js"},"response":{"status":200}},
{"startedDateTime":"2026-01-01T00:00:03Z","request":{"method":"OPTIONS","url":"http://example.test/a"},"response":{"status":204}}
]}}`

const apiOpenAPI = `openapi: 3.0.3
info: {title: test, version: "1"}
servers: [{url: https://example.test/v1}]
paths:
  /users/{id}:
    post:
      parameters:
        - {name: id, in: path, required: true, schema: {type: integer, minimum: 1}}
        - {name: tags, in: query, schema: {type: array, items: {type: string}}, example: [one, two]}
      requestBody:
        content:
          application/json:
            schema:
              type: object
              required: [age]
              properties:
                age: {type: integer, minimum: 1, maximum: 10}
      responses:
        "201": {description: created}
`

type uploadPart struct{ name, filename, content string }

func performUpload(t *testing.T, srv *Server, path string, parts ...uploadPart) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for _, item := range parts {
		var part io.Writer
		var err error
		if item.filename != "" {
			part, err = writer.CreateFormFile(item.name, item.filename)
		} else {
			part, err = writer.CreateFormField(item.name)
		}
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(part, item.content)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "/api/v1/recordings/import/"+path, bytes.NewReader(body.Bytes()))
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.ContentLength = -1 // enforce the limit independently of Content-Length
	w := httptest.NewRecorder()
	srv.router.ServeHTTP(w, req)
	return w
}

func TestHARUploadStoresExactRequestsAndIsIdempotent(t *testing.T) {
	stored := make(map[string]model.RecordingSession)
	srv := newTestServer(t, func(cfg *testServerConfig) {
		cfg.Recordings = &mockRecordingStore{upsertFn: func(_ context.Context, s model.RecordingSession) (bool, error) {
			if _, exists := stored[s.ID]; exists {
				return false, nil
			}
			stored[s.ID] = s
			return true, nil
		}}
	})
	for pass := 0; pass < 2; pass++ {
		w := performUpload(t, srv, "har", uploadPart{"file", "traffic.har", apiHAR}, uploadPart{"exclude_patterns", "", "*/health"})
		if w.Code != 201 {
			t.Fatal(w.Code, w.Body.String())
		}
		var result importResult
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if result.Filtered != 3 || result.SourceEntries != 4 || result.Total != 1 || result.SourceVersion != "1.2" || result.Failed != 0 || result.Imported+result.Skipped != 1 {
			t.Fatalf("wrong import counts: %+v", result)
		}
		if pass == 0 && result.Imported != 1 || pass == 1 && result.Skipped != 1 {
			t.Fatal("repeat upload was not skipped")
		}
	}
	if len(stored) != 1 {
		t.Fatal("duplicate recording")
	}
	for _, session := range stored {
		ex := session.Entries[0]
		if ex.Request.Path != "/a%2Fb%3Fc" || ex.Request.Query != "q=1&q=2" || len(ex.Request.Headers["X-Test"]) != 2 || ex.DurationMs != 12 || ex.Response.BodyB64 != "AP8=" {
			t.Fatalf("lossy HAR import: %+v", ex)
		}
		decoded, _ := base64.StdEncoding.DecodeString(ex.Request.BodyB64)
		if string(decoded) != `{"age":1}` {
			t.Fatal("body was lost")
		}
	}
}

func TestOpenAPIUploadSeedsCanBeMutatedAndReplayed(t *testing.T) {
	var stored model.RecordingSession
	calls := 0
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if !strings.HasPrefix(r.URL.Path, "/api/users/") || len(r.URL.Query()["tags"]) != 2 {
			t.Error("generated URL lost path or array serialization")
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if _, ok := body["age"].(float64); !ok {
			t.Error("schema mutation lost numeric type")
		}
		w.WriteHeader(201)
	}))
	defer target.Close()
	srv := newTestServer(t, func(cfg *testServerConfig) {
		cfg.Recordings = &mockRecordingStore{upsertFn: func(_ context.Context, s model.RecordingSession) (bool, error) { stored = s; return true, nil }}
	})
	w := performUpload(t, srv, "openapi", uploadPart{"file", "api.yaml", apiOpenAPI}, uploadPart{"base_url", "", target.URL + "/api"})
	if w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	var result importResult
	_ = json.Unmarshal(w.Body.Bytes(), &result)
	if result.Imported != 1 || result.SourceEntries != 1 || result.SourceVersion != "3.0.3" || len(stored.Entries[0].Request.SchemaHints) < 3 {
		t.Fatalf("missing seeds/hints: %+v %+v", result, stored)
	}
	pipeline := mutate.NewPipeline(model.MutationConfig{SchemaAware: true, Intensity: 1}, mutate.PipelineResources{})
	var output mutate.MutationResult
	for seed := int64(0); seed < 100; seed++ {
		candidate := pipeline.Mutate(stored.Entries[0], rand.New(rand.NewSource(seed)), 1)
		if candidate.Exchange.Request.BodyB64 != stored.Entries[0].Request.BodyB64 {
			output = candidate
			break
		}
	}
	if output.Status != mutate.MutationApplied || len(output.Changes) == 0 {
		t.Fatalf("schema-aware seed is unusable: %+v", output)
	}
	replay := replayer.New(nil, zerolog.Nop()).ReplayExchange(context.Background(), output.Exchange, target.URL, nil)
	if replay.Err != nil || replay.StatusCode != 201 || calls != 1 {
		t.Fatalf("import/mutate/replay failed: %+v", replay)
	}
}

func TestUploadValidationRejectsBeforePersistence(t *testing.T) {
	writes := 0
	srv := newTestServer(t, func(cfg *testServerConfig) {
		cfg.Recordings = &mockRecordingStore{upsertFn: func(context.Context, model.RecordingSession) (bool, error) { writes++; return true, nil }}
	})
	cases := []struct {
		path   string
		parts  []uploadPart
		status int
	}{
		{"har", []uploadPart{{"file", "bad.har", "{"}}, 400},
		{"har", []uploadPart{{"file", "empty.har", ""}}, 400},
		{"har", []uploadPart{{"exclude_patterns", "", "/"}}, 400},
		{"har", []uploadPart{{"file", "a.har", apiHAR}, {"file", "b.har", apiHAR}}, 400},
		{"har", []uploadPart{{"file", "a.har", apiHAR}, {"unexpected", "", "yes"}}, 400},
		{"har", []uploadPart{{"file", "a.har", apiHAR}, {"exclude_patterns", "", strings.Repeat("x\n", 65)}}, 400},
		{"openapi", []uploadPart{{"file", "a.yaml", apiOpenAPI}, {"base_url", "", "ftp://example.test"}}, 400},
		{"openapi", []uploadPart{{"file", "a.yaml", apiOpenAPI}, {"base_url", "", "http://example.test:99999"}}, 400},
		{"openapi", []uploadPart{{"file", "a.yaml", apiOpenAPI}, {"base_url", "", "http://example.test?x=1"}}, 400},
		{"openapi", []uploadPart{{"file", "a.yaml", strings.Replace(apiOpenAPI, "3.0.3", "3.2.0", 1)}}, 400},
		{"har", []uploadPart{{"file", "big.har", strings.Repeat("x", maxImportBytes+1)}}, 413},
	}
	for _, tc := range cases {
		w := performUpload(t, srv, tc.path, tc.parts...)
		if w.Code != tc.status {
			t.Fatalf("%s got %d want %d: %s", tc.path, w.Code, tc.status, w.Body.String())
		}
	}
	if writes != 0 {
		t.Fatal("invalid upload changed corpus")
	}
}

func TestUploadOpenAPI31PersistsVersionAndValidatedSeeds(t *testing.T) {
	writes := 0
	srv := newTestServer(t, func(cfg *testServerConfig) {
		cfg.Recordings = &mockRecordingStore{upsertFn: func(_ context.Context, s model.RecordingSession) (bool, error) {
			writes++
			if len(s.Entries) != 1 || len(s.Entries[0].Request.SchemaHints) == 0 {
				t.Error("missing seed or hints")
			}
			return true, nil
		}}
	})
	w := performUpload(t, srv, "openapi", uploadPart{"file", "api.yaml", strings.Replace(apiOpenAPI, "3.0.3", "3.1.1", 1)})
	var result importResult
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if w.Code != 201 || writes != 1 || result.SourceVersion != "3.1.1" || result.Imported != 1 {
		t.Fatalf("status=%d result=%+v writes=%d", w.Code, result, writes)
	}
}

func TestHARFilteredAndImportStoreFailureCounts(t *testing.T) {
	srv := newTestServer(t)
	w := performUpload(t, srv, "har", uploadPart{"file", "all.har", apiHAR}, uploadPart{"exclude_patterns", "", "*"})
	if w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	var result importResult
	_ = json.Unmarshal(w.Body.Bytes(), &result)
	if result.Filtered != 4 || result.Imported != 0 || result.Total != 0 || result.SessionIDs == nil {
		t.Fatalf("bad all-filtered result: %+v", result)
	}
	calls := 0
	srv = newTestServer(t, func(cfg *testServerConfig) {
		cfg.Recordings = &mockRecordingStore{upsertFn: func(context.Context, model.RecordingSession) (bool, error) {
			calls++
			if calls == 1 {
				return false, errors.New("private database detail")
			}
			return true, nil
		}}
	})
	w = performUpload(t, srv, "har", uploadPart{"file", "traffic.har", apiHAR})
	_ = json.Unmarshal(w.Body.Bytes(), &result)
	if w.Code != 201 || result.Total != 2 || result.Failed != 1 || result.Imported != 1 || strings.Contains(w.Body.String(), "private database detail") {
		t.Fatalf("incorrect partial import result: %s", w.Body.String())
	}
}

func TestJSONImportUnknownLengthLimitAndTrailingDocument(t *testing.T) {
	srv := newTestServer(t)
	for _, tc := range []struct {
		body   string
		status int
	}{
		{`{"sessions":[]} {"sessions":[]}`, 400},
		{`{"sessions":[],"large":"` + strings.Repeat("x", maxImportBytes) + `"}`, 413},
	} {
		req := httptest.NewRequest("POST", "/api/v1/recordings/import", strings.NewReader(tc.body))
		req.ContentLength = -1
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		srv.router.ServeHTTP(w, req)
		if w.Code != tc.status {
			t.Fatal(w.Code, w.Body.String())
		}
	}
}
