package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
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

// Build a real upload so file limits are tested separately from its envelope.
func importUploadRequest(t *testing.T, path, data string) *http.Request {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, err := writer.CreateFormFile("file", "input.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(part, data); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/recordings/import/"+path, &body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	return req
}

func TestImportFileBudgetDoesNotIncludeMultipartEnvelope(t *testing.T) {
	for _, knownLength := range []bool{true, false} {
		t.Run(fmt.Sprint(knownLength), func(t *testing.T) {
			writes := 0
			srv := newTestServer(t, func(cfg *testServerConfig) {
				cfg.Recordings = &mockRecordingStore{upsertFn: func(context.Context, model.RecordingSession) (bool, error) {
					writes++
					return true, nil
				}}
			})
			// JSON whitespace pads a valid archive to the advertised file limit.
			data := apiHAR + strings.Repeat(" ", maxImportBytes-len(apiHAR))
			for _, extra := range []int{0, 1} {
				req := importUploadRequest(t, "har", data+strings.Repeat(" ", extra))
				if !knownLength {
					req.ContentLength = -1
				}
				w := httptest.NewRecorder()
				srv.router.ServeHTTP(w, req)
				want := http.StatusCreated
				if extra > 0 {
					want = http.StatusRequestEntityTooLarge
				}
				if w.Code != want {
					t.Fatal(w.Code, w.Body.String())
				}
			}
			if writes != 2 {
				t.Fatal("oversized file reached persistence", writes)
			}
		})
	}
}

func TestCanceledImportDoesNotWriteRecordings(t *testing.T) {
	for _, tc := range []struct{ path, data string }{{"har", apiHAR}, {"openapi", apiOpenAPI}} {
		t.Run(tc.path, func(t *testing.T) {
			writes := 0
			srv := newTestServer(t, func(cfg *testServerConfig) {
				cfg.Recordings = &mockRecordingStore{upsertFn: func(context.Context, model.RecordingSession) (bool, error) {
					writes++
					return true, nil
				}}
			})
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			req := importUploadRequest(t, tc.path, tc.data).WithContext(ctx)
			w := httptest.NewRecorder()
			srv.router.ServeHTTP(w, req)
			if w.Code != 499 || writes != 0 || !strings.Contains(w.Body.String(), `"CANCELED"`) {
				t.Fatal("canceled import was accepted", w.Code, writes, w.Body.String())
			}
		})
	}
}

func TestHARUploadReplaysExactBinaryRequest(t *testing.T) {
	// Only this loopback fixture receives traffic; importing itself sends none.
	calls := 0
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		body, err := io.ReadAll(r.Body)
		if err != nil || !bytes.Equal(body, []byte{0, 255, 13, 10}) || r.RequestURI != "/upload/a%2Fb?x=1&x=2" || len(r.Header.Values("X-Test")) != 2 {
			t.Error("HAR replay changed request bytes", r.RequestURI, body, err)
		}
		w.WriteHeader(http.StatusCreated)
	}))
	defer target.Close()
	var stored model.RecordingSession
	srv := newTestServer(t, func(cfg *testServerConfig) {
		cfg.Recordings = &mockRecordingStore{upsertFn: func(_ context.Context, row model.RecordingSession) (bool, error) {
			stored = row
			return true, nil
		}}
	})
	har := fmt.Sprintf(`{"log":{"version":"1.2","entries":[{"startedDateTime":"2026-10-16T00:00:00Z","request":{"method":"POST","url":%q,"headers":[{"name":"X-Test","value":"one"},{"name":"x-test","value":"two"}],"postData":{"mimeType":"application/octet-stream","encoding":"base64","text":"AP8NCg=="}},"response":{"status":201,"content":{"encoding":"base64","text":"AP8="}},"time":12}]}}`, target.URL+"/upload/a%2Fb?x=1&x=2")
	w := performUpload(t, srv, "har", uploadPart{"file", "binary.har", har})
	if w.Code != http.StatusCreated || len(stored.Entries) != 1 || calls != 0 {
		t.Fatal(w.Code, w.Body.String(), calls)
	}
	if stored.Entries[0].Response.BodyB64 != "AP8=" || stored.Entries[0].DurationMs != 12 {
		t.Fatal("HAR response metadata was lost")
	}
	out := replayer.New(nil, zerolog.Nop()).ReplayExchange(context.Background(), stored.Entries[0], target.URL, nil)
	if out.Err != nil || out.StatusCode != http.StatusCreated || calls != 1 {
		t.Fatal(out, calls)
	}
}

func TestOpenAPI31UploadMutatesAndReplaysSerializedPathAndQuery(t *testing.T) {
	for _, location := range []string{"path", "query"} {
		t.Run(location, func(t *testing.T) {
			calls := 0
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if !strings.HasPrefix(r.URL.Path, "/api/users/;id=") || r.URL.Query().Get("filter[age]") == "" || r.URL.Query().Has("filter") {
					t.Error("serialized parameter framing changed", r.RequestURI)
				}
				if location == "path" && r.URL.Path == "/api/users/;id=5" || location == "query" && r.URL.Query().Get("filter[age]") == "5" {
					t.Error("selected parameter was not mutated", r.RequestURI)
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			defer target.Close()
			var stored model.RecordingSession
			srv := newTestServer(t, func(cfg *testServerConfig) {
				cfg.Recordings = &mockRecordingStore{upsertFn: func(_ context.Context, row model.RecordingSession) (bool, error) {
					// Simulate the JSONB serialization boundary before using hints.
					encoded, _ := json.Marshal(row)
					return true, json.Unmarshal(encoded, &stored)
				}}
			})
			spec := `{"openapi":"3.1.1","info":{"title":"acceptance","version":"1"},"paths":{"/users/{id}":{"get":{"parameters":[{"name":"id","in":"path","required":true,"style":"matrix","schema":{"type":"integer","minimum":1,"maximum":10},"example":5},{"name":"filter","in":"query","style":"deepObject","explode":true,"schema":{"type":"object","properties":{"age":{"type":"integer","minimum":1,"maximum":10}}},"example":{"age":5}}],"responses":{"204":{"description":"ok"}}}}}}`
			w := performUpload(t, srv, "openapi", uploadPart{"file", "api31.json", spec}, uploadPart{"base_url", "", target.URL + "/api"})
			if w.Code != http.StatusCreated || len(stored.Entries) != 1 || calls != 0 {
				t.Fatal(w.Code, w.Body.String(), calls)
			}
			// Isolate each imported hint so both branches are exercised deterministically.
			ex := stored.Entries[0]
			var selected []model.ParameterHint
			for _, hint := range ex.Request.SchemaHints {
				if hint.Location == location {
					selected = append(selected, hint)
				}
			}
			ex.Request.SchemaHints = selected
			changed := (&mutate.SchemaAwareMutator{}).Mutate(ex, rand.New(rand.NewSource(4)), 1)
			if changed.Status != mutate.MutationApplied {
				t.Fatal("imported hint is unusable", changed)
			}
			replay := replayer.New(nil, zerolog.Nop()).ReplayExchange(context.Background(), changed.Exchange, target.URL, nil)
			if replay.Err != nil || replay.StatusCode != http.StatusNoContent || calls != 1 {
				t.Fatal(replay, calls)
			}
		})
	}
}
