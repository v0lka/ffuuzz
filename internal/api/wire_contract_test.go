package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
)

const wireDocumentURL = "https://ffuuzz.invalid/control-api"

func wireDocument(t *testing.T) (map[string]any, *jsonschema.Compiler) {
	t.Helper()
	_, source, _, _ := runtime.Caller(0)
	data, err := os.ReadFile(filepath.Join(filepath.Dir(source), "../../specs/contracts/control-api.openapi.json"))
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	compiler := jsonschema.NewCompiler()
	if err := compiler.AddResource(wireDocumentURL, document); err != nil {
		t.Fatal(err)
	}
	return document, compiler
}

func wirePointer(value string) string {
	return strings.NewReplacer("~", "~0", "/", "~1").Replace(value)
}

// Registered routes, declared views and generated paths must change together.
func TestControlContractCoversRegisteredRoutes(t *testing.T) {
	srv := newTestServer(t)
	actual := map[string]bool{}
	for _, route := range srv.router.Routes() {
		if !strings.HasPrefix(route.Path, "/api/v1/") {
			continue
		}
		parts := strings.Split(strings.TrimPrefix(route.Path, "/api/v1"), "/")
		for i, part := range parts {
			if strings.HasPrefix(part, ":") {
				parts[i] = "{" + part[1:] + "}"
			}
		}
		actual[route.Method+" "+strings.Join(parts, "/")] = true
	}
	declared := map[string]bool{}
	for _, c := range ControlWireContracts() {
		key := c.Method + " " + c.Path
		if declared[key] {
			t.Errorf("duplicate wire contract: %s", key)
		}
		declared[key] = true
		if !actual[key] {
			t.Errorf("contract has no registered route: %s", key)
		}
	}
	for key := range actual {
		if !declared[key] {
			t.Errorf("registered route has no wire contract: %s", key)
		}
	}
	document, _ := wireDocument(t)
	generated := map[string]bool{}
	for path, item := range document["paths"].(map[string]any) {
		for method := range item.(map[string]any) {
			generated[strings.ToUpper(method)+" "+path] = true
		}
	}
	for key := range actual {
		if !generated[key] {
			t.Errorf("generated contract omits route: %s", key)
		}
	}
	for key := range generated {
		if !actual[key] {
			t.Errorf("generated contract has a stale route: %s", key)
		}
	}
}

// Exercise real handlers, including unavailable capabilities and empty pages.
func TestControlContractMatchesHandlerResponses(t *testing.T) {
	document, compiler := wireDocument(t)
	srv := newTestServer(t)
	for _, c := range ControlWireContracts() {
		t.Run(c.Method+" "+c.Path, func(t *testing.T) {
			path := c.Path
			for _, part := range strings.Split(path, "/") {
				if strings.HasPrefix(part, "{") {
					value := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
					if part == "{key}" {
						value = strings.Repeat("a", 64)
					}
					path = strings.ReplaceAll(path, part, value)
				}
			}
			req := httptest.NewRequest(c.Method, "/api/v1"+path, strings.NewReader("{}"))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Idempotency-Key", "contract-check-0001")
			out := httptest.NewRecorder()
			srv.router.ServeHTTP(out, req)
			validateWireResponse(t, document, compiler, c.Method, c.Path, out)
		})
	}
}

// Successful projections test values that default unavailable fixtures cannot reach.
func TestControlContractMatchesSuccessfulCommands(t *testing.T) {
	const id = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	cfg := baseValidConfig()
	campaign := model.Campaign{ID: id, Name: "contract fixture", Status: model.CampaignCreated, Config: cfg}
	srv := newTestServer(t, func(c *testServerConfig) {
		c.Baselines = &baselineTestReader{snapshots: []model.BaselineSnapshot{apiBaseline()}}
		c.Campaigns = &mockCampaignStore{getByIDFn: func(context.Context, string) (*model.Campaign, error) { return &campaign, nil },
			listFn: func(context.Context, string, int, int) ([]model.Campaign, error) {
				return []model.Campaign{campaign}, nil
			}}
		c.Recordings = &mockRecordingStore{getByIDFn: func(context.Context, string, bool, int) (*model.RecordingSession, error) {
			return &model.RecordingSession{ID: id}, nil
		},
			listFn: func(context.Context, int, int, string, string) ([]model.RecordingSession, error) {
				return []model.RecordingSession{{ID: id}}, nil
			}}
	})
	document, compiler := wireDocument(t)
	for _, tc := range []struct {
		method, path, template string
		body                   any
		status                 int
	}{
		{"POST", "/campaigns", "/campaigns", map[string]any{"name": "contract fixture", "config": cfg, "recording_ids": []string{id}}, 202},
		{"POST", "/campaigns/validate", "/campaigns/validate", cfg, 200},
		{"POST", "/campaigns/" + id, "/campaigns/{id}", map[string]any{"name": "updated", "config": cfg}, 200},
		{"GET", "/campaigns/" + id, "/campaigns/{id}", nil, 200},
		{"GET", "/campaigns", "/campaigns", nil, 200},
		{"GET", "/campaigns/" + id + "/baselines", "/campaigns/{id}/baselines", nil, 200},
		{"GET", "/campaigns/" + id + "/baselines/" + strings.Repeat("a", 64), "/campaigns/{id}/baselines/{key}", nil, 200},
		{"GET", "/recordings/" + id, "/recordings/{id}", nil, 200},
		{"PATCH", "/recordings/" + id + "/kind", "/recordings/{id}/kind", map[string]any{"kind": "independent"}, 200},
		{"GET", "/recordings", "/recordings", nil, 200},
		{"POST", "/recordings/import", "/recordings/import", map[string]any{"sessions": []model.RecordingSession{{ID: id}}}, 201},
		{"DELETE", "/recordings/by-prefix?scheme=https&host=example.com&port=443&path_prefix=/", "/recordings/by-prefix", nil, 200},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			data, err := json.Marshal(tc.body)
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(tc.method, "/api/v1"+tc.path, strings.NewReader(string(data)))
			req.Header.Set("Content-Type", "application/json")
			if tc.method == "POST" && tc.path == "/campaigns" {
				req.Header.Set("Idempotency-Key", t.Name())
			}
			out := httptest.NewRecorder()
			srv.router.ServeHTTP(out, req)
			if out.Code != tc.status {
				t.Fatalf("status=%d body=%s", out.Code, out.Body.String())
			}
			validateWireResponse(t, document, compiler, tc.method, tc.template, out)
		})
	}
}

func validateWireResponse(t *testing.T, document map[string]any, compiler *jsonschema.Compiler, method, path string, out *httptest.ResponseRecorder) {
	t.Helper()
	responses := document["paths"].(map[string]any)[path].(map[string]any)[strings.ToLower(method)].(map[string]any)["responses"].(map[string]any)
	status := strconv.Itoa(out.Code)
	response, exists := responses[status]
	if !exists {
		if out.Code < http.StatusBadRequest {
			t.Fatalf("undocumented success %d: %s", out.Code, out.Body.String())
		}
		status, response = "default", responses["default"]
	}
	if out.Code == http.StatusNoContent {
		if out.Body.Len() != 0 {
			t.Fatal("204 response has a body")
		}
		return
	}
	if !strings.HasPrefix(out.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("expected JSON, got %q", out.Header().Get("Content-Type"))
	}
	if _, ok := response.(map[string]any)["content"].(map[string]any)["application/json"]; !ok {
		t.Fatal("JSON response has no schema")
	}
	ref := fmt.Sprintf("%s#/paths/%s/%s/responses/%s/content/application~1json/schema", wireDocumentURL, wirePointer(path), strings.ToLower(method), status)
	compiled, err := compiler.Compile(ref)
	if err != nil {
		t.Fatal(err)
	}
	var body any
	if err := json.Unmarshal(out.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if err := compiled.Validate(body); err != nil {
		t.Fatalf("response violates contract: %v\n%s", err, out.Body.String())
	}
	// A missing error code or wrong object shape must not pass a permissive schema.
	if status == "default" {
		delete(body.(map[string]any), "error")
		if compiled.Validate(body) == nil {
			t.Fatal("error envelope is not enforced")
		}
	}
	if object, ok := body.(map[string]any); ok && path != "/findings/{id}/artifact" {
		for key, value := range object {
			if _, scalar := value.(string); scalar {
				object[key] = []any{}
				if compiled.Validate(object) == nil {
					t.Fatalf("field %q lost its type contract", key)
				}
				break
			}
		}
	}
}

// List and detail endpoints must retain their redacted, protocol-specific shapes.
type contractGRPCFlow struct{ detailAPIFlow }

func (f contractGRPCFlow) Finding(context.Context, string) (*model.GRPCFinding, error) {
	return &model.GRPCFinding{ID: f.id, CampaignID: f.id, Criterion: model.GRPCCriterion{Kind: "status"}}, nil
}
func (f contractGRPCFlow) List(ctx context.Context, kind, _ string, _, _ int) ([]model.GRPCObject, error) {
	var value any
	switch kind {
	case "recording":
		value, _ = f.Recording(ctx, f.id)
	case "finding":
		value, _ = f.Finding(ctx, f.id)
	case "campaign":
		value = model.GRPCCampaign{ID: f.id, Status: "FINISHED"}
	}
	data, err := json.Marshal(value)
	return []model.GRPCObject{{Kind: kind, Data: data}}, err
}
func TestControlContractMatchesGRPCProjections(t *testing.T) {
	const id = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	service := operations.NewEphemeral(operations.Config{GRPCFlow: contractGRPCFlow{detailAPIFlow{id: id}}})
	t.Cleanup(func() {
		if err := service.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	srv := newTestServer(t, func(c *testServerConfig) { c.Operations = service })
	document, compiler := wireDocument(t)
	for _, tc := range []struct{ path, template string }{
		{"/grpc/recordings/" + id, "/grpc/recordings/{id}"},
		{"/grpc/findings/" + id, "/grpc/findings/{id}"},
		{"/grpc/recordings/" + id + "/detail", "/grpc/recordings/{id}/detail"},
		{"/grpc/recordings", "/grpc/recordings"},
		{"/grpc/findings", "/grpc/findings"},
		{"/grpc/campaigns", "/grpc/campaigns"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			out := httptest.NewRecorder()
			srv.router.ServeHTTP(out, httptest.NewRequest("GET", "/api/v1"+tc.path, nil))
			if out.Code != 200 || strings.Contains(out.Body.String(), "PRIVATE_") {
				t.Fatal(out.Code, out.Body.String())
			}
			validateWireResponse(t, document, compiler, "GET", tc.template, out)
		})
	}
}

// Raw downloads preserve old extensions and numeric seeds without upgrading bytes.
func TestControlContractPreservesHistoricalArtifactDownload(t *testing.T) {
	const id = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	data := []byte(`{"finding_id":"` + id + `","mutation_seed":17,"legacy_extension":true}`)
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "historical.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	srv := newTestServer(t, func(c *testServerConfig) {
		c.ArtifactDir = root
		c.Artifacts = &mockArtifactStore{getByFindingIDFn: func(context.Context, string) (*model.Artifact, error) {
			return &model.Artifact{FindingID: id, FilePath: "historical.json"}, nil
		}}
	})
	out := httptest.NewRecorder()
	srv.router.ServeHTTP(out, httptest.NewRequest("GET", "/api/v1/findings/"+id+"/artifact", nil))
	if out.Code != 200 || out.Body.String() != string(data) {
		t.Fatal(out.Code, out.Body.String())
	}
	document, compiler := wireDocument(t)
	validateWireResponse(t, document, compiler, "GET", "/findings/{id}/artifact", out)
}
