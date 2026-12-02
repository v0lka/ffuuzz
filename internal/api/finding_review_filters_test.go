package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations/contract"
)

type reviewFilterAPIStore struct {
	*mockFindingStore
	read func(contract.FindingReadFilter, int, int) ([]model.Finding, error)
}

func (s *reviewFilterAPIStore) ListFiltered(_ context.Context, filter contract.FindingReadFilter, limit, offset int) ([]model.Finding, error) {
	return s.read(filter, limit, offset)
}

func TestFindingReviewFiltersReachGlobalCampaignAndExportReads(t *testing.T) {
	const campaign = "11111111-1111-4111-8111-111111111111"
	for _, path := range []string{
		"/api/v1/findings?campaign_id=" + campaign,
		"/api/v1/campaigns/" + campaign + "/findings?",
		"/api/v1/findings/export?format=json&campaign_id=" + campaign,
	} {
		t.Run(path, func(t *testing.T) {
			calls := 0
			server := newTestServer(t, func(cfg *testServerConfig) {
				cfg.Campaigns = &mockCampaignStore{getByIDFn: func(context.Context, string) (*model.Campaign, error) {
					return &model.Campaign{ID: campaign}, nil
				}}
				cfg.Findings = &reviewFilterAPIStore{mockFindingStore: &mockFindingStore{}, read: func(filter contract.FindingReadFilter, limit, offset int) ([]model.Finding, error) {
					calls++
					if filter.CampaignID != campaign || filter.Severity != "HIGH" || filter.ReviewLabel != "true_positive" || filter.ReviewPriority != "unassigned" || offset != 20 || (limit != 20 && limit != 21) {
						t.Fatalf("route dropped filters: %+v limit=%d offset=%d", filter, limit, offset)
					}
					return nil, nil
				}}
			})
			response := httptest.NewRecorder()
			server.router.ServeHTTP(response, httptest.NewRequest("GET", path+"&severity=HIGH&review_label=true_positive&review_priority=unassigned&limit=20&offset=20", nil))
			if response.Code != 204 && response.Code != 200 {
				t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
			}
			if calls != 1 {
				t.Fatalf("expected one filtered query, got %d", calls)
			}
		})
	}
}

func TestFindingReviewSummaryWireKeepsUnknownAndZeroSeparate(t *testing.T) {
	const findingID = "44444444-4444-4444-8444-444444444444"
	zero := 0
	for _, summary := range []*model.FindingReviewSummary{nil, {Revision: 2, Label: "unknown"}, {Revision: 3, Label: "false_positive", Priority: &zero}} {
		server := newTestServer(t, func(cfg *testServerConfig) {
			cfg.Findings = &mockFindingStore{getByIDFn: func(context.Context, string) (*model.Finding, error) {
				return &model.Finding{ID: findingID, HumanReview: summary}, nil
			}}
		})
		response := httptest.NewRecorder()
		server.router.ServeHTTP(response, httptest.NewRequest("GET", "/api/v1/findings/"+findingID, nil))
		if response.Code != 200 {
			t.Fatal(response.Code, response.Body.String())
		}
		var body map[string]json.RawMessage
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if (body["human_review"] == nil) != (summary == nil) {
			t.Fatal("no review was conflated with unknown", response.Body.String())
		}
		if summary != nil && summary.Priority != nil && !strings.Contains(string(body["human_review"]), `"priority":0`) {
			t.Fatal("zero priority was lost", response.Body.String())
		}
	}
}
