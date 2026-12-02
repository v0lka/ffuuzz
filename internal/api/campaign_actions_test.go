package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"ffuuzz/internal/mcp"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
)

const actionCampaignID = "11111111-1111-1111-1111-111111111111"

// A command response must arrive while preparation is still blocked.
func campaignCommandRequest(t *testing.T, srv *Server, ctx context.Context, action string, keys ...string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/campaigns/"+actionCampaignID+"/"+action, nil)
	for _, key := range keys {
		req.Header.Add("Idempotency-Key", key)
	}
	w := httptest.NewRecorder()
	done := make(chan struct{})
	go func() { srv.router.ServeHTTP(w, req); close(done) }()
	select {
	case <-done:
		return w
	case <-time.After(2 * time.Second):
		t.Fatal("command response waited for campaign preparation")
		return nil
	}
}

func decodeCampaignReceipt(t *testing.T, w *httptest.ResponseRecorder) operations.Operation {
	t.Helper()
	var receipt operations.Operation
	if w.Code != http.StatusAccepted || json.Unmarshal(w.Body.Bytes(), &receipt) != nil || receipt.ID == "" {
		t.Fatalf("expected an accepted receipt: %d %s", w.Code, w.Body.String())
	}
	if w.Header().Get("Location") != "/api/v1/operations/"+receipt.ID || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("receipt location or cache policy missing: %v", w.Header())
	}
	if strings.Contains(w.Body.String(), "key_hash") || strings.Contains(w.Body.String(), "fingerprint") {
		t.Fatal("private receipt fields escaped")
	}
	return receipt
}

// Polling observes the accepted operation; it never resubmits the command.
func pollCampaignReceipt(t *testing.T, srv *Server, id string) operations.Operation {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		w := httptest.NewRecorder()
		srv.router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/operations/"+id, nil))
		var o operations.Operation
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &o) != nil {
			t.Fatalf("receipt read failed: %d %s", w.Code, w.Body.String())
		}
		if o.State().Terminal() {
			return o
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("accepted operation did not finish")
	return operations.Operation{}
}

func assertCampaignCommandFailure(t *testing.T, srv *Server, action, code string) {
	t.Helper()
	receipt := decodeCampaignReceipt(t, campaignCommandRequest(t, srv, context.Background(), action, t.Name()))
	done := pollCampaignReceipt(t, srv, receipt.ID)
	if done.Status != "FAILED" || done.ErrorCode != code {
		t.Fatalf("command result = %+v, want FAILED/%s", done, code)
	}
}

// Header failures reject acceptance without touching campaign state.
func TestCampaignCommandRequiresOneBoundedIdempotencyKey(t *testing.T) {
	for _, action := range []string{"start", "stop"} {
		for _, keys := range [][]string{nil, {""}, {strings.Repeat("x", 129)}, {"one", "two"}} {
			srv := newTestServer(t, func(cfg *testServerConfig) {
				cfg.Campaigns = &mockCampaignStore{getByIDFn: func(context.Context, string) (*model.Campaign, error) {
					t.Error("invalid key reached campaign storage")
					return nil, nil
				}}
			})
			w := campaignCommandRequest(t, srv, context.Background(), action, keys...)
			if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "INVALID_REQUEST_KEY") {
				t.Fatalf("invalid key accepted: %d %s", w.Code, w.Body.String())
			}
		}
	}
}

// This runner separates acceptance, preparation and the persisted campaign state.
type receiptCampaignRunner struct {
	mu      sync.Mutex
	status  model.CampaignStatus
	starts  int
	entered chan struct{}
	release chan struct{}
}

func (r *receiptCampaignRunner) campaign(_ context.Context, id string) (*model.Campaign, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return &model.Campaign{ID: id, Status: r.status, Config: model.CampaignConfig{
		Target: model.TargetURL{BaseURL: "http://example.invalid"},
		Limits: model.CampaignLimits{Workers: 1, RPS: 1, MaxTests: 1, ReqTimeoutMs: 1000},
	}}, nil
}

func (r *receiptCampaignRunner) StartCampaign(ctx context.Context, _ *model.Campaign) error {
	r.mu.Lock()
	r.starts++
	r.status = model.CampaignStarting
	r.mu.Unlock()
	close(r.entered)
	select {
	case <-r.release:
		r.mu.Lock()
		r.status = model.CampaignRunning
		r.mu.Unlock()
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *receiptCampaignRunner) StopCampaign(context.Context, string) error {
	r.mu.Lock()
	r.status = model.CampaignStopped
	r.mu.Unlock()
	return nil
}

// REST and the SDK client must retrieve one shared receipt in either direction.
func TestCampaignAcceptanceSharedAcrossRESTAndMCP(t *testing.T) {
	for _, restFirst := range []bool{true, false} {
		t.Run(map[bool]string{true: "REST_first", false: "MCP_first"}[restFirst], func(t *testing.T) {
			runner := &receiptCampaignRunner{status: model.CampaignCreated, entered: make(chan struct{}), release: make(chan struct{})}
			service := operations.NewEphemeral(operations.Config{Campaigns: &mockCampaignStore{getByIDFn: runner.campaign}, Runner: runner})
			t.Cleanup(func() { _ = service.Close(context.Background()) })
			srv := newTestServer(t, func(cfg *testServerConfig) { cfg.Operations = service })
			a, b := sdk.NewInMemoryTransports()
			ss, err := mcp.New(service).SDK.Connect(context.Background(), a, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = ss.Close() })
			client, err := sdk.NewClient(&sdk.Implementation{Name: "receipt-test", Version: "1"}, nil).Connect(context.Background(), b, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = client.Close() })
			in := operations.CampaignAction{CampaignID: actionCampaignID, RequestKey: "shared-protocol-key"}
			callMCP := func() operations.Operation {
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				result, err := client.CallTool(ctx, &sdk.CallToolParams{Name: "start_campaign", Arguments: in})
				if err != nil || result.IsError {
					t.Fatalf("MCP acceptance failed: %+v, %v", result, err)
				}
				encoded, err := json.Marshal(result.StructuredContent)
				if err != nil {
					t.Fatal(err)
				}
				var output struct {
					Data operations.Operation `json:"data"`
				}
				if err := json.Unmarshal(encoded, &output); err != nil {
					t.Fatal(err)
				}
				return output.Data
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			callREST := func() operations.Operation {
				return decodeCampaignReceipt(t, campaignCommandRequest(t, srv, ctx, "start", in.RequestKey))
			}
			first, second := callREST, callMCP
			if !restFirst {
				first, second = second, first
			}
			accepted := first()
			duplicate := second()
			if accepted.ID == "" || accepted.ID != duplicate.ID || accepted.RunID != accepted.ID || duplicate.RunID != accepted.RunID {
				t.Fatalf("transport retry created another operation: %+v / %+v", accepted, duplicate)
			}
			// Losing the REST connection must leave the already accepted preparation live.
			cancel()
			select {
			case <-runner.entered:
			case <-time.After(2 * time.Second):
				t.Fatal("accepted preparation did not run")
			}
			close(runner.release)
			done := pollCampaignReceipt(t, srv, accepted.ID)
			if done.Status != "COMPLETED" || done.ResourceID != actionCampaignID || done.RunID != accepted.RunID {
				t.Fatalf("accepted preparation did not complete: %+v", done)
			}
			runner.mu.Lock()
			starts, status := runner.starts, runner.status
			runner.mu.Unlock()
			if starts != 1 || status != model.CampaignRunning {
				t.Fatalf("command and campaign state diverged: starts=%d, status=%s", starts, status)
			}
			conflict := campaignCommandRequest(t, srv, context.Background(), "stop", in.RequestKey)
			if conflict.Code != http.StatusConflict || !strings.Contains(conflict.Body.String(), "IDEMPOTENCY_CONFLICT") {
				t.Fatalf("changed action reused a key: %d %s", conflict.Code, conflict.Body.String())
			}
			stop := decodeCampaignReceipt(t, campaignCommandRequest(t, srv, context.Background(), "stop", "separate-stop"))
			if done := pollCampaignReceipt(t, srv, stop.ID); done.Status != "COMPLETED" {
				t.Fatalf("accepted stop failed: %+v", done)
			}
		})
	}
}
