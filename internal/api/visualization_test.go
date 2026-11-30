package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"ffuuzz/internal/model"
	"github.com/gin-gonic/gin"
)

type timelineMock struct {
	mockFindingStore
	fail          bool
	limit, offset int
}

func (m *timelineMock) ListTimeline(_ context.Context, _ string, limit, offset int) ([]model.FindingTimelineItem, error) {
	m.limit, m.offset = limit, offset
	if m.fail {
		return nil, errors.New("private-database-path")
	}
	return []model.FindingTimelineItem{{ID: "finding", Method: "GET", Endpoint: "/items?token=private-secret", MutationType: strings.Repeat("x", 300)}}, nil
}

func TestVisualizationLegacyAvailabilityAndSSE(t *testing.T) {
	const id = "11111111-1111-1111-1111-111111111111"
	for _, available := range []bool{false, true} {
		var visual *model.CampaignVisualization
		if available {
			visual = &model.CampaignVisualization{Version: 1, Available: true, TestsTotal: 3}
		}
		srv := newTestServer(t, func(c *testServerConfig) {
			c.Campaigns = &mockCampaignStore{getByIDFn: func(context.Context, string) (*model.Campaign, error) {
				return &model.Campaign{ID: id, Status: model.CampaignFinished, Execution: model.ExecutionStats{Visualization: visual}}, nil
			}}
		})
		w := httptest.NewRecorder()
		srv.router.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/campaigns/"+id+"/visualization", nil))
		var got struct {
			Visualization model.CampaignVisualization `json:"visualization"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != 200 || got.Visualization.Available != available {
			t.Fatalf("legacy/read contract: %d %s", w.Code, w.Body.String())
		}
		w = httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(w)
		ctx.Request = httptest.NewRequest("GET", "/", nil)
		if !srv.sendStatsEvent(ctx, id) {
			t.Fatal("terminal SSE must end")
		}
		if available && !strings.Contains(w.Body.String(), `"visualization":{"version":1,"available":true`) {
			t.Fatalf("SSE dropped measured history: %s", w.Body.String())
		}
	}
}

func TestCampaignTimelineMetadataLimitsAndErrors(t *testing.T) {
	for _, fail := range []bool{false, true} {
		findings := &timelineMock{fail: fail}
		srv := newTestServer(t, func(c *testServerConfig) {
			c.Findings = findings
			c.Campaigns = &mockCampaignStore{getByIDFn: func(_ context.Context, id string) (*model.Campaign, error) { return &model.Campaign{ID: id}, nil }}
		})
		w := httptest.NewRecorder()
		srv.router.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/campaigns/11111111-1111-1111-1111-111111111111/timeline?limit=500&offset=4", nil))
		if fail {
			if w.Code != 500 || strings.Contains(w.Body.String(), "private-database-path") {
				t.Fatal(w.Code, w.Body.String())
			}
			continue
		}
		if w.Code != 200 || findings.limit != 50 || findings.offset != 4 || strings.Contains(w.Body.String(), "private-secret") {
			t.Fatal(w.Code, w.Body.String())
		}
		var body struct {
			Items []model.FindingTimelineItem `json:"items"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || len(body.Items) != 1 || len(body.Items[0].MutationType) != 128 {
			t.Fatalf("bounded metadata: %s", w.Body.String())
		}
	}
}
