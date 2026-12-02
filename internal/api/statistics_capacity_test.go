package api

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
)

type unavailableStatistics struct{ campaignQueries }

func (unavailableStatistics) CampaignStatistics(context.Context, string) (*model.CampaignStats, error) {
	return nil, operations.Fail("BUSY", "statistics reader limit reached", operations.KindBusy)
}

// Capacity errors retain their retryable transport category, rather than becoming 500.
func TestStatisticsCapacityReturnsTooManyRequests(t *testing.T) {
	server := newTestServer(t)
	server.campaignQueries = unavailableStatistics{}
	response := httptest.NewRecorder()
	server.router.ServeHTTP(response, httptest.NewRequest("GET", "/api/v1/campaigns/aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa/stats", nil))
	if response.Code != 429 || !strings.Contains(response.Body.String(), `"error":"BUSY"`) {
		t.Fatal(response.Code, response.Body.String())
	}
}
