package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"ffuuzz/internal/grpcreplay"
	"ffuuzz/internal/grpcschema"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
)

// Real preparation validates the public input; execution stays deterministic.
type apiGRPCReplayer struct{ calls atomic.Int32 }

func (*apiGRPCReplayer) Check(ctx context.Context, schema *model.GRPCSchema, in model.GRPCReplayInput) error {
	return grpcreplay.New(nil).Check(ctx, schema, in)
}
func (r *apiGRPCReplayer) Replay(_ context.Context, schema *model.GRPCSchema, in model.GRPCReplayInput) (*model.GRPCReplayResult, error) {
	r.calls.Add(1)
	return &model.GRPCReplayResult{Exchange: model.GRPCExchange{SchemaID: schema.ID, Method: in.Method, StatusMessage: "PRIVATE_REMOTE", Responses: []model.GRPCMessage{{Payload: []byte("PRIVATE_BODY")}}}, Stats: model.GRPCReplayStats{Attempts: 1}}, nil
}

func TestGRPCRESTReplayValidationStatusAndPrivacy(t *testing.T) {
	schema, err := grpcschema.Compile(context.Background(), grpcschema.Input{Files: []grpcschema.Source{{Name: "api.proto", Content: `syntax="proto3";message E {string text=1;}service S{rpc Call(E)returns(E);rpc Watch(E)returns(stream E);}`}}})
	if err != nil {
		t.Fatal(err)
	}
	runner := &apiGRPCReplayer{}
	service := operations.NewEphemeral(operations.Config{GRPCSchemas: &apiSchemaStore{rows: map[string]model.GRPCSchema{schema.ID: *schema}}, GRPCReplayer: runner})
	defer func() { _ = service.Close(context.Background()) }()
	srv := newTestServer(t, func(cfg *testServerConfig) { cfg.Operations = service })
	do := func(method, path, body, media string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.ContentLength = -1
		r.Header.Set("Content-Type", media)
		w := httptest.NewRecorder()
		srv.router.ServeHTTP(w, r)
		return w
	}
	in := operations.GRPCReplayAction{RequestKey: uuid.NewString(), Request: model.GRPCReplayInput{SchemaID: schema.ID, Method: "/S/Call", TargetURL: "http://localhost:50051", RequestJSON: `{"text":"PRIVATE_INPUT"}`, Metadata: map[string][]string{"authorization": {"PRIVATE_TOKEN"}}}}
	body, _ := json.Marshal(in)
	first := do("POST", "/api/v1/grpc/replay", string(body), "application/json")
	var receipt operations.Operation
	if err := json.Unmarshal(first.Body.Bytes(), &receipt); err != nil || first.Code != 202 || first.Header().Get("Cache-Control") != "no-store" {
		t.Fatal(first.Code, first.Body.String(), err)
	}
	deadline := time.Now().Add(time.Second)
	for {
		w := do("GET", "/api/v1/operations/"+receipt.ID, "", "")
		if err := json.Unmarshal(w.Body.Bytes(), &receipt); err != nil || w.Code != 200 || strings.Contains(w.Body.String(), "PRIVATE_") {
			t.Fatal(w.Code, w.Body.String(), err)
		}
		if receipt.Status == "COMPLETED" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("operation not completed")
		}
		time.Sleep(time.Millisecond)
	}
	again := do("POST", "/api/v1/grpc/replay", string(body), "application/json")
	var duplicate operations.Operation
	_ = json.Unmarshal(again.Body.Bytes(), &duplicate)
	if again.Code != 202 || duplicate.ID != receipt.ID || runner.calls.Load() != 1 {
		t.Fatal(again.Code, duplicate, runner.calls.Load())
	}
	for _, tc := range []struct {
		body, media string
		status      int
	}{
		{string(body), "text/plain", 415}, {string(body) + " {}", "application/json", 400},
		{`{"request_key":"x","path":"PRIVATE_PATH"}`, "application/json", 400},
		{`{"request_key":"x","request":{"insecure_skip_verify":true}}`, "application/json", 400},
		{strings.Replace(string(body), "/S/Call", "/S/Watch", 1), "application/json", 409},
		{`{"request_key":"` + uuid.NewString() + `","request":{"schema_id":"` + schema.ID + `","method":"/S/Watch","target_url":"http://localhost"}}`, "application/json", 422},
		{`{"request_key":"x","request":{"request_json":"` + strings.Repeat("x", operations.MaxGRPCReplayInputBytes) + `"}}`, "application/json", 413},
	} {
		w := do("POST", "/api/v1/grpc/replay", tc.body, tc.media)
		if w.Code != tc.status || strings.Contains(w.Body.String(), "PRIVATE_") {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	for _, tc := range []struct {
		id     string
		status int
	}{{"bad", 400}, {uuid.NewString(), 404}} {
		if w := do("GET", "/api/v1/operations/"+tc.id, "", ""); w.Code != tc.status {
			t.Fatal(w.Code, w.Body.String())
		}
	}
}
