package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/mcp"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

type apiRunControl struct{ row model.RunControl }

func (s *apiRunControl) Request(_ context.Context, kind, resource, run string) (*model.RunControl, error) {
	if kind != s.row.Kind || resource != s.row.ResourceID || run != s.row.RunID {
		return nil, nil
	}
	copy := s.row
	copy.Requested = true
	return &copy, nil
}
func (s *apiRunControl) Get(_ context.Context, id string) (*model.RunControl, error) {
	if id == s.row.ID {
		copy := s.row
		return &copy, nil
	}
	return nil, nil
}
func (s *apiRunControl) ForRun(ctx context.Context, k, r, id string) (*model.RunControl, error) {
	return s.Request(ctx, k, r, id)
}
func (*apiRunControl) Pending(context.Context) ([]model.RunControl, error) { return nil, nil }

// REST and SDK clients use the same run-bound receipt without an idempotency key.
func TestRunStopTransportContract(t *testing.T) {
	const run = "22222222-2222-4222-8222-222222222222"
	controls := &apiRunControl{row: model.RunControl{ID: "33333333-3333-4333-8333-333333333333", Kind: "http", ResourceID: actionCampaignID, RunID: run, CreatedAt: time.Now().UTC()}}
	service := operations.NewEphemeral(operations.Config{RunControls: controls, CancelRun: func(model.RunControl) {}})
	t.Cleanup(func() { _ = service.Close(context.Background()) })
	srv := newTestServer(t, func(cfg *testServerConfig) { cfg.Operations = service })
	for _, key := range []string{"", "legacy-header"} {
		req := httptest.NewRequest("POST", "/api/v1/campaigns/"+actionCampaignID+"/stop?run_id="+run, nil)
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		w := httptest.NewRecorder()
		srv.router.ServeHTTP(w, req)
		receipt := decodeCampaignReceipt(t, w)
		if receipt.ID != controls.row.ID || receipt.RunID != run {
			t.Fatal(receipt)
		}
	}
	// MCP's generated input schema must also permit a missing key.
	a, b := sdk.NewInMemoryTransports()
	session, err := mcp.New(service).SDK.Connect(context.Background(), a, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	client, err := sdk.NewClient(&sdk.Implementation{Name: "run-stop", Version: "1"}, nil).Connect(context.Background(), b, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	result, err := client.CallTool(context.Background(), &sdk.CallToolParams{Name: "stop_campaign", Arguments: map[string]any{"campaign_id": actionCampaignID, "run_id": run}})
	if err != nil || result.IsError {
		t.Fatal(result, err)
	}
	raw, _ := json.Marshal(result.StructuredContent)
	if !strings.Contains(string(raw), controls.row.ID) {
		t.Fatal(string(raw))
	}
}

// Native Stop shares one reserved run identity; other gRPC actions still need keys.
func TestGRPCRunStopTransportContract(t *testing.T) {
	const pathID = "ABCDEFAB-CDEF-4ABC-8DEF-ABCDEFABCDEF"
	id := strings.ToLower(pathID)
	controls := &apiRunControl{row: model.RunControl{ID: "33333333-3333-4333-8333-333333333333", Kind: "grpc", ResourceID: id, RunID: id, CreatedAt: time.Now().UTC()}}
	var cancellations atomic.Int32
	service := operations.NewEphemeral(operations.Config{RunControls: controls, CancelRun: func(model.RunControl) { cancellations.Add(1) }})
	t.Cleanup(func() { _ = service.Close(context.Background()) })
	srv := newTestServer(t, func(cfg *testServerConfig) { cfg.Operations = service })
	stopPath := "/api/v1/grpc/campaigns/" + pathID + "/stop"
	for _, tc := range []struct {
		name, path, body, code string
		status                 int
	}{
		{"omitted key", stopPath, `{}`, "", http.StatusAccepted},
		{"empty key", stopPath, `{"request_key":""}`, "", http.StatusAccepted},
		{"legacy key and TLS", stopPath, `{"request_key":"legacy-key","tls":{"root_ca_pem":"legacy-ca"}}`, "", http.StatusAccepted},
		{"canonical body identity", stopPath, `{"id":"` + id + `"}`, "", http.StatusAccepted},
		{"missing body", stopPath, "", "INVALID_BODY", http.StatusBadRequest},
		{"null body", stopPath, "null", "INVALID_BODY", http.StatusBadRequest},
		{"array body", stopPath, `[]`, "INVALID_BODY", http.StatusBadRequest},
		{"scalar body", stopPath, `true`, "INVALID_BODY", http.StatusBadRequest},
		{"null key", stopPath, `{"request_key":null}`, "INVALID_BODY", http.StatusBadRequest},
		{"nonstring key", stopPath, `{"request_key":17}`, "INVALID_BODY", http.StatusBadRequest},
		{"different identity", stopPath, `{"id":"bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"}`, "INVALID_ID", http.StatusBadRequest},
		{"unknown field", stopPath, `{"PRIVATE_FIELD":true}`, "INVALID_BODY", http.StatusBadRequest},
		{"unknown nested TLS field", stopPath, `{"tls":{"PRIVATE_FIELD":true}}`, "INVALID_BODY", http.StatusBadRequest},
		{"malformed JSON", stopPath, `{"request_key":`, "INVALID_BODY", http.StatusBadRequest},
		{"trailing JSON", stopPath, `{} {}`, "INVALID_BODY", http.StatusBadRequest},
		{"reproduce still requires key", "/api/v1/grpc/findings/" + pathID + "/reproduce", `{}`, "INVALID_REQUEST_KEY", http.StatusBadRequest},
		{"replay still requires key", "/api/v1/grpc/recordings/" + pathID + "/replay", `{}`, "INVALID_REQUEST_KEY", http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := cancellations.Load()
			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			srv.router.ServeHTTP(w, req)
			if w.Code != tc.status || strings.Contains(w.Body.String(), "PRIVATE_") {
				t.Fatalf("%d %s", w.Code, w.Body.String())
			}
			if tc.code != "" {
				if cancellations.Load() != before {
					t.Fatal("rejected input reached cancellation")
				}
				var failure struct{ Error string }
				if err := json.Unmarshal(w.Body.Bytes(), &failure); err != nil || failure.Error != tc.code {
					t.Fatalf("%s: %s", tc.code, w.Body.String())
				}
				return
			}
			var receipt operations.Operation
			if err := json.Unmarshal(w.Body.Bytes(), &receipt); err != nil {
				t.Fatal(err)
			}
			if receipt.ID != controls.row.ID || receipt.ResourceID != id || receipt.RunID != id || receipt.Status != "COMPLETED" || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("Stop did not retain its exact run identity", receipt)
			}
		})
	}
	t.Run("non-JSON content type", func(t *testing.T) {
		before := cancellations.Load()
		req := httptest.NewRequest(http.MethodPost, stopPath, strings.NewReader(`{}`))
		req.Header.Set("Content-Type", "text/plain")
		w := httptest.NewRecorder()
		srv.router.ServeHTTP(w, req)
		if w.Code != http.StatusUnsupportedMediaType || cancellations.Load() != before {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
	})

	// Exercise the actual SDK schema and application decoder without network targets.
	a, b := sdk.NewInMemoryTransports()
	session, err := mcp.New(service).SDK.Connect(context.Background(), a, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	client, err := sdk.NewClient(&sdk.Implementation{Name: "grpc-run-stop", Version: "1"}, nil).Connect(context.Background(), b, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	for _, arguments := range []map[string]any{
		{"id": id}, {"id": id, "request_key": ""}, {"id": id, "request_key": "legacy-key", "tls": map[string]any{"root_ca_pem": "legacy-ca"}},
	} {
		result, err := client.CallTool(context.Background(), &sdk.CallToolParams{Name: "stop_grpc_campaign", Arguments: arguments})
		if err != nil || result.IsError {
			t.Fatal(result, err)
		}
		data, err := json.Marshal(result.StructuredContent)
		if err != nil || !strings.Contains(string(data), controls.row.ID) {
			t.Fatal("MCP did not return the reserved Stop receipt", string(data), err)
		}
	}
	for _, arguments := range []map[string]any{
		{}, {"id": id, "request_key": nil}, {"id": id, "request_key": 17}, {"id": id, "PRIVATE_FIELD": true},
		{"id": id, "tls": map[string]any{"PRIVATE_FIELD": true}},
	} {
		before := cancellations.Load()
		result, err := client.CallTool(context.Background(), &sdk.CallToolParams{Name: "stop_grpc_campaign", Arguments: arguments})
		if err != nil || !result.IsError {
			t.Fatal("invalid MCP Stop arguments accepted", result, err)
		}
		if cancellations.Load() != before {
			t.Fatal("rejected MCP input reached cancellation")
		}
	}
	t.Run("null MCP arguments", func(t *testing.T) {
		before := cancellations.Load()
		result, err := client.CallTool(context.Background(), &sdk.CallToolParams{Name: "stop_grpc_campaign", Arguments: json.RawMessage(`null`)})
		if err != nil || !result.IsError || cancellations.Load() != before {
			t.Fatal("null MCP arguments reached cancellation", result, err)
		}
	})
}
