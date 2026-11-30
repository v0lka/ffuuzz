package mcp

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

type deadlineCampaignQueries struct{ campaignQueries }

func (deadlineCampaignQueries) Campaign(ctx context.Context, _ string) (*model.Campaign, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func (deadlineCampaignQueries) CampaignStatus(ctx context.Context, _ string) (*operations.CampaignStatus, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

type deadlineFindingQueries struct{ findingOps }

func (deadlineFindingQueries) FindingDetail(ctx context.Context, _ string) (*operations.FindingDetail, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestServerReadDeadlineBoundsToolsResourcesAndPrompts(t *testing.T) {
	s, _, _, _ := fixture(t)
	s.readTimeout = 20 * time.Millisecond
	s.campaignQueries = deadlineCampaignQueries{s.campaignQueries}
	s.findingOps = deadlineFindingQueries{s.findingOps}
	c := client(t, s)
	const id = "11111111-1111-1111-1111-111111111111"
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	r, err := c.CallTool(ctx, &sdk.CallToolParams{Name: "get_campaign_status", Arguments: CampaignInput{CampaignID: id}})
	if err != nil || !r.IsError || !strings.Contains(string(mustJSON(t, r)), "TIMEOUT") {
		t.Fatal("tool did not time out on the server", r, err)
	}
	if _, err := c.ReadResource(ctx, &sdk.ReadResourceParams{URI: "ffuuzz://campaigns/" + id}); err == nil || !strings.Contains(err.Error(), "TIMEOUT") {
		t.Fatal("resource did not time out on the server", err)
	}
	if _, err := c.GetPrompt(ctx, &sdk.GetPromptParams{Name: "analyze_finding", Arguments: map[string]string{"finding_id": id}}); err == nil || !strings.Contains(err.Error(), "TIMEOUT") {
		t.Fatal("prompt did not time out on the server", err)
	}
	if ctx.Err() != nil {
		t.Fatal("client deadline ended the read", ctx.Err())
	}
	if _, err := c.ListTools(ctx, nil); err != nil {
		t.Fatal("timeout closed the session", err)
	}
}

func TestHTTPReadDeadlineBoundsToolsResourcesAndPrompts(t *testing.T) {
	s, _, _, _ := fixture(t)
	s.readTimeout = 20 * time.Millisecond
	s.campaignQueries = deadlineCampaignQueries{s.campaignQueries}
	s.findingOps = deadlineFindingQueries{s.findingOps}
	token := strings.Repeat("r", 40)
	h := s.HTTP(token, nil)
	for _, body := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_campaign_status","arguments":{"campaign_id":"11111111-1111-1111-1111-111111111111"}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"resources/read","params":{"uri":"ffuuzz://campaigns/11111111-1111-1111-1111-111111111111"}}`,
		`{"jsonrpc":"2.0","id":3,"method":"prompts/get","params":{"name":"analyze_finding","arguments":{"finding_id":"11111111-1111-1111-1111-111111111111"}}}`,
	} {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, controlHTTPRequest(token, body).WithContext(ctx))
		if w.Code != 200 || !strings.Contains(w.Body.String(), "TIMEOUT") || ctx.Err() != nil {
			t.Fatal("HTTP read relied on the client deadline", w.Code, w.Body.String())
		}
		cancel()
	}
}

func TestReadBudgetPreservesWatchWindowAndAcceptedJobs(t *testing.T) {
	s, campaigns, _, _ := fixture(t)
	s.readTimeout = 5 * time.Millisecond
	const id = "11111111-1111-1111-1111-111111111111"
	campaigns.rows[id] = model.Campaign{ID: id, Status: model.CampaignRunning}
	c := client(t, s)
	result := output(t, call(t, c, "watch_progress", operations.ProgressInput{Kind: "campaign", ID: id, WaitSeconds: 1}))
	if result["window_expired"] != true {
		t.Fatal("read deadline replaced the watch window", result)
	}
	jobCtx := make(chan context.Context, 1)
	release := make(chan struct{})
	defer close(release)
	add(s, "test_accepted_deadline", "test", false, func(ctx context.Context, in struct{}) (any, error) {
		if _, ok := ctx.Deadline(); ok {
			return nil, context.DeadlineExceeded
		}
		return testService(s).Submit(ctx, "deadline-acceptance", "test", in, func(job context.Context) (string, error) {
			jobCtx <- job
			select {
			case <-job.Done():
				return "", job.Err()
			case <-release:
				return id, nil
			}
		})
	})
	accepted := output(t, call(t, c, "test_accepted_deadline", struct{}{}))
	if accepted["id"] == "" {
		t.Fatal("missing acceptance", accepted)
	}
	select {
	case ctx := <-jobCtx:
		select {
		case <-ctx.Done():
			t.Fatal("accepted work inherited the read budget", ctx.Err())
		case <-time.After(30 * time.Millisecond):
		}
	case <-time.After(time.Second):
		t.Fatal("accepted work did not start")
	}
}
