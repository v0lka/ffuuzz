package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ffuuzz/internal/grpcschema"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
)

type apiSchemaStore struct {
	rows map[string]model.GRPCSchema
	fail bool
}

func (s *apiSchemaStore) Save(_ context.Context, row *model.GRPCSchema) (*model.GRPCSchema, bool, error) {
	if s.fail {
		return nil, false, errors.New("private SQL /server/path")
	}
	if old, ok := s.rows[row.ID]; ok {
		return &old, false, nil
	}
	s.rows[row.ID] = *row
	return row, true, nil
}
func (s *apiSchemaStore) GetByID(_ context.Context, id string) (*model.GRPCSchema, error) {
	row, ok := s.rows[id]
	if !ok {
		return nil, nil
	}
	return &row, nil
}

func TestProtoRESTImportReadAndValidation(t *testing.T) {
	store := &apiSchemaStore{rows: map[string]model.GRPCSchema{}}
	service := operations.NewEphemeral(operations.Config{GRPCSchemas: store})
	t.Cleanup(func() { _ = service.Close(context.Background()) })
	srv := newTestServer(t, func(cfg *testServerConfig) { cfg.Operations = service })
	input := grpcschema.Input{Files: []grpcschema.Source{{Name: "api.proto", Content: `syntax="proto2"; message E { optional string text=1 [default="PRIVATE_DEFAULT"]; } service S { rpc Call(E) returns(E); }`}}}
	body, _ := json.Marshal(input)
	do := func(method, path, body, contentType string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.ContentLength = -1
		r.Header.Set("Content-Type", contentType)
		w := httptest.NewRecorder()
		srv.router.ServeHTTP(w, r)
		return w
	}
	for i, status := range []int{201, 200} {
		w := do("POST", "/api/v1/recordings/import/proto", string(body), "application/json")
		if w.Code != status || w.Header().Get("Cache-Control") != "no-store" || strings.Contains(w.Body.String(), "PRIVATE_DEFAULT") {
			t.Fatal(i, w.Code, w.Body.String())
		}
		var result operations.ProtoImportResult
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		for query, code := range map[string]int{"": 200, "?limit=1&offset=1": 200, "?limit=no": 400, "?limit=0": 400, "?limit=51": 400, "?offset=-1": 400} {
			get := do("GET", "/api/v1/grpc/schemas/"+result.Schema.ID+query, "", "application/json")
			if get.Code != code || strings.Contains(get.Body.String(), "PRIVATE_DEFAULT") {
				t.Fatal(get.Code, get.Body.String())
			}
		}
	}
	for _, tc := range []struct {
		body, media string
		status      int
	}{
		{string(body), "text/plain", 415},
		{string(body) + " {}", "application/json", 400},
		{`{"files":[],"path":"/tmp/a.proto"}`, "application/json", 400},
		{`{"files":[{"name":"../secret.proto","content":"secret"}]}`, "application/json", 400},
		{`{"files":[{"name":"bad.proto","content":"private_literal malformed"}]}`, "application/json", 400},
		{`{"files":[{"name":"big.proto","content":"` + strings.Repeat("a", grpcschema.MaxJSONBytes) + `"}]}`, "application/json", 413},
	} {
		w := do("POST", "/api/v1/recordings/import/proto", tc.body, tc.media)
		if w.Code != tc.status || strings.Contains(w.Body.String(), "private_literal") || strings.Contains(w.Body.String(), "/tmp") {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	if len(store.rows) != 1 {
		t.Fatal("invalid requests persisted", len(store.rows))
	}
	store.fail = true
	if w := do(http.MethodPost, "/api/v1/recordings/import/proto", string(body), "application/json"); w.Code != 500 || strings.Contains(w.Body.String(), "private SQL") || strings.Contains(w.Body.String(), "/server/") {
		t.Fatal(w.Code, w.Body.String())
	}
}

// The new route inherits the same local-browser protection as other controls.
func TestProtoRESTRejectsForeignOrigin(t *testing.T) {
	srv := newTestServer(t, func(cfg *testServerConfig) { cfg.Addr = "127.0.0.1:8081" })
	req := httptest.NewRequest("POST", "http://127.0.0.1:8081/api/v1/recordings/import/proto", strings.NewReader(`{"files":[]}`))
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://foreign.example")
	w := httptest.NewRecorder()
	srv.httpServer.Handler.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatal("cross-origin control accepted", w.Code, w.Body.String())
	}
}
