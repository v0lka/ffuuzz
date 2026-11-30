package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/mcp"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func campaignCreationRequest(t *testing.T, srv *Server, ctx context.Context, path string, body any, keys ...string) *httptest.ResponseRecorder {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/campaigns"+path, bytes.NewReader(data))
	req.Header.Set("Content-Type", "application/json")
	for _, key := range keys {
		req.Header.Add("Idempotency-Key", key)
	}
	w := httptest.NewRecorder()
	srv.router.ServeHTTP(w, req)
	return w
}

// Lost responses, concurrent retries and protocol changes must not repeat creation.
func TestCampaignCreationAcceptanceSharedAcrossRESTAndMCP(t *testing.T) {
	for _, restFirst := range []bool{true, false} {
		t.Run(map[bool]string{true: "REST_first", false: "MCP_first"}[restFirst], func(t *testing.T) {
			var writes atomic.Int32
			var stale atomic.Bool
			entered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			t.Cleanup(func() { once.Do(func() { close(release) }) })
			service := operations.NewEphemeral(operations.Config{
				Recordings: &mockRecordingStore{getByIDFn: func(_ context.Context, id string, _ bool, _ int) (*model.RecordingSession, error) {
					if stale.Load() {
						return nil, nil
					}
					return &model.RecordingSession{ID: id}, nil
				}},
				Campaigns: &mockCampaignStore{createFn: func(ctx context.Context, c model.Campaign) error {
					if writes.Add(1) == 1 {
						close(entered)
					}
					select {
					case <-release:
						return ctx.Err()
					case <-ctx.Done():
						return ctx.Err()
					}
				}},
			})
			t.Cleanup(func() { once.Do(func() { close(release) }); _ = service.Close(context.Background()) })
			srv := newTestServer(t, func(cfg *testServerConfig) { cfg.Operations = service })
			a, b := sdk.NewInMemoryTransports()
			ss, err := mcp.New(service).SDK.Connect(context.Background(), a, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = ss.Close() })
			client, err := sdk.NewClient(&sdk.Implementation{Name: "create-test", Version: "1"}, nil).Connect(context.Background(), b, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = client.Close() })
			var body createCampaignRequest
			if err := json.Unmarshal([]byte(validCampaignBody()), &body); err != nil {
				t.Fatal(err)
			}
			// Validation normalizes these values; the receipt must still identify the original input.
			body.Config.Limits.EndpointWeights = []model.EndpointWeightOverride{{Method: "get", Path: "/api//items/123/", Weight: 2}}
			key := "cross-transport-create"
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			callREST := func() operations.Operation {
				return decodeCampaignReceipt(t, campaignCreationRequest(t, srv, ctx, "", body, key))
			}
			callMCP := func() operations.Operation {
				callCtx, cancelCall := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancelCall()
				result, err := client.CallTool(callCtx, &sdk.CallToolParams{Name: "create_campaign", Arguments: mcp.CreateAction{RequestKey: key, Name: body.Name, RecordingIDs: body.RecordingIDs, Config: body.Config}})
				if err != nil || result.IsError {
					t.Fatalf("MCP create failed: %+v %v", result, err)
				}
				data, err := json.Marshal(result.StructuredContent)
				if err != nil {
					t.Fatal(err)
				}
				var out struct {
					Data operations.Operation `json:"data"`
				}
				if err := json.Unmarshal(data, &out); err != nil {
					t.Fatal(err)
				}
				return out.Data
			}
			first, second := callREST, callMCP
			if !restFirst {
				first, second = second, first
			}
			accepted := first()
			if accepted.ResourceID == "" || accepted.Kind != "create_campaign" {
				t.Fatal("missing planned campaign identity", accepted)
			}
			if duplicate := second(); duplicate.ID != accepted.ID || duplicate.ResourceID != accepted.ResourceID {
				t.Fatal("protocol retry diverged", duplicate, accepted)
			}
			select {
			case <-entered:
			case <-time.After(2 * time.Second):
				t.Fatal("accepted create did not execute")
			}
			cancel()
			// A repeat does not depend on recordings still existing after acceptance.
			stale.Store(true)
			var wait sync.WaitGroup
			for range 12 {
				wait.Go(func() {
					w := campaignCreationRequest(t, srv, context.Background(), "", body, key)
					if duplicate := decodeCampaignReceipt(t, w); duplicate.ID != accepted.ID {
						t.Error("concurrent retry duplicated receipt", duplicate)
					}
				})
			}
			wait.Wait()
			changed := body
			changed.Name = "different"
			conflict := campaignCreationRequest(t, srv, context.Background(), "", changed, key)
			if conflict.Code != http.StatusConflict || !strings.Contains(conflict.Body.String(), "IDEMPOTENCY_CONFLICT") {
				t.Fatal("changed payload was accepted", conflict.Code, conflict.Body.String())
			}
			once.Do(func() { close(release) })
			done := pollCampaignReceipt(t, srv, accepted.ID)
			if done.Status != "COMPLETED" || done.ResourceID != accepted.ResourceID || writes.Load() != 1 {
				t.Fatal("creation repeated or was canceled by disconnect", done, writes.Load())
			}
		})
	}
}

func TestCampaignCreationRequiresOneBoundedKey(t *testing.T) {
	for _, path := range []string{"", "/quick"} {
		for _, keys := range [][]string{nil, {""}, {strings.Repeat("x", 129)}, {"one", "two"}} {
			srv := newTestServer(t)
			var body any = createCampaignRequest{Name: "test", RecordingIDs: []string{actionCampaignID}, Config: model.CampaignConfig{}}
			if path != "" {
				body = map[string]any{"name": "test", "filter": map[string]any{"scheme": "http", "host": "target.test", "port": 80}}
			}
			w := campaignCreationRequest(t, srv, context.Background(), path, body, keys...)
			if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "INVALID_REQUEST_KEY") {
				t.Fatal(w.Code, w.Body.String())
			}
		}
	}
}
