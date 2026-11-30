package operations

import (
	"encoding/json"
	"strings"
	"testing"

	"ffuuzz/internal/model"
)

func TestDashboardHistoryCannotOverflowOrExpandMCPStatus(t *testing.T) {
	// Adversarially long path metadata is allowed locally but not added to model context.
	visual := &model.CampaignVisualization{Available: true, Version: 1}
	for range model.MaxVisualizationEndpoints {
		visual.Endpoints = append(visual.Endpoints, model.EndpointCoverage{Method: "GET", Path: "/" + strings.Repeat("<private>", 60), RequestsSent: 1})
	}
	for range model.MaxVisualizationPoints {
		visual.Points = append(visual.Points, model.CampaignTimePoint{TestsTotal: 1000})
	}
	execution := model.ExecutionStats{Available: true, RequestsSent: 1200, Visualization: visual}
	status := &CampaignStatus{Campaign: &model.Campaign{Execution: execution}, Stats: &model.CampaignStats{Execution: execution}}
	data, err := SanitizeJSON(status)
	if err != nil || len(data) > MaxOutputBytes || strings.Contains(string(data), "visualization") || strings.Contains(string(data), "private") {
		t.Fatalf("dashboard leaked into status: bytes=%d err=%v", len(data), err)
	}
	var got CampaignStatus
	if err := json.Unmarshal(data, &got); err != nil || got.Stats.Execution.RequestsSent != 1200 || got.Campaign.Execution.RequestsSent != 1200 {
		t.Fatal("lost existing execution counters")
	}
	if status.Campaign.Execution.Visualization == nil || len(visual.Endpoints) != model.MaxVisualizationEndpoints {
		t.Fatal("redaction mutated local history")
	}
}
