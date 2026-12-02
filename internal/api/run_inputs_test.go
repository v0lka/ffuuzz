package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"ffuuzz/internal/mcp"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

type repeatRunnerFixture struct {
	calls atomic.Int32
	err   error
}

func (r *repeatRunnerFixture) RepeatCampaignRun(context.Context, *model.Campaign, string) error {
	r.calls.Add(1)
	return r.err
}

type runInputDeleteFixture struct{ calls int }

func (r *runInputDeleteFixture) DeleteRunInputs(context.Context, string, string) error {
	r.calls++
	return nil
}

// REST and MCP share the receipt and cannot issue the repeated run twice.
func TestRunRepeatAcceptanceSharedWithMCPAndPrivateInputErrors(t *testing.T) {
	run := "22222222-2222-4222-8222-222222222222"
	for _, denied := range []bool{false, true} {
		t.Run(map[bool]string{false: "accepted", true: "expired"}[denied], func(t *testing.T) {
			runner := &repeatRunnerFixture{}
			if denied {
				runner.err = model.ErrRunInputsUnavailable
			}
			store := &mockCampaignStore{getByIDFn: func(context.Context, string) (*model.Campaign, error) {
				return &model.Campaign{ID: actionCampaignID, Status: model.CampaignFinished}, nil
			}}
			ops := operations.NewEphemeral(operations.Config{Campaigns: store, RunRepeater: runner})
			defer func() { _ = ops.Close(context.Background()) }()
			srv := newTestServer(t, func(cfg *testServerConfig) { cfg.Operations = ops })
			action := "runs/" + run + "/repeat"
			receipt := decodeCampaignReceipt(t, campaignCommandRequest(t, srv, context.Background(), action, "same-repeat"))
			server := mcp.New(ops)
			a, b := sdk.NewInMemoryTransports()
			serverSession, err := server.SDK.Connect(context.Background(), a, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = serverSession.Close() }()
			client, err := sdk.NewClient(&sdk.Implementation{Name: "repeat-client", Version: "1"}, nil).Connect(context.Background(), b, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = client.Close() }()
			result, err := client.CallTool(context.Background(), &sdk.CallToolParams{Name: "repeat_campaign_run", Arguments: operations.RepeatRunAction{CampaignID: actionCampaignID, RunID: run, RequestKey: "same-repeat"}})
			if err != nil || result.IsError {
				t.Fatal("MCP retry rejected", result, err)
			}
			finished := pollCampaignReceipt(t, srv, receipt.ID)
			if runner.calls.Load() != 1 || finished.ResourceID != actionCampaignID {
				t.Fatal("repeat deduplication or identity failed", runner.calls.Load(), finished)
			}
			if denied && (finished.Status != "FAILED" || finished.ErrorCode != "RUN_INPUTS_UNAVAILABLE") || !denied && finished.Status != "COMPLETED" {
				t.Fatal(finished)
			}
		})
	}
}

// Removing private inputs retains history and enforces ownership before storage access.
func TestDeleteRunInputsOwnershipAndIdempotency(t *testing.T) {
	id := "22222222-2222-4222-8222-222222222222"
	deleter := &runInputDeleteFixture{}
	ops := operations.NewEphemeral(operations.Config{Runs: &runReaderFixture{campaign: actionCampaignID, id: id}, RunInputs: deleter})
	defer func() { _ = ops.Close(context.Background()) }()
	srv := newTestServer(t, func(cfg *testServerConfig) { cfg.Operations = ops })
	for _, tc := range []struct {
		campaign, run string
		status        int
	}{
		{actionCampaignID, id, 204}, {actionCampaignID, id, 204}, {"33333333-3333-4333-8333-333333333333", id, 404}, {actionCampaignID, "invalid", 400},
	} {
		response := httptest.NewRecorder()
		srv.router.ServeHTTP(response, httptest.NewRequest(http.MethodDelete, "/api/v1/campaigns/"+tc.campaign+"/runs/"+tc.run+"/inputs", nil))
		if response.Code != tc.status || strings.Contains(response.Body.String(), "PRIVATE") {
			t.Fatal(tc, response.Code, response.Body.String())
		}
	}
	if deleter.calls != 2 {
		t.Fatal("invalid owner reached delete store", deleter.calls)
	}
}
