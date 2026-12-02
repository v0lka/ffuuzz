package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"ffuuzz/internal/model"
)

// Campaign reads retain their validation order, request context and public error contract.
func TestCampaignLookupContractsAcrossHandlers(t *testing.T) {
	type contextKey struct{}
	const campaignID = "11111111-1111-1111-1111-111111111111"
	for _, route := range []struct {
		name, method, suffix, body, errorCode string
		bounded                               bool
	}{
		{"campaign", "GET", "", "", "GET_FAILED", false},
		{"config", "GET", "/config", "", "GET_FAILED", false},
		{"findings", "GET", "/findings", "", "GET_FAILED", false},
		{"baselines", "GET", "/baselines", "", "GET_FAILED", false},
		{"analysis", "GET", "/analysis-progress", "", "GET_FAILED", false},
		{"stream", "GET", "/stream", "", "GET_FAILED", true},
		{"visualization", "GET", "/visualization", "", "VISUALIZATION_FAILED", true},
		{"timeline", "GET", "/timeline", "", "TIMELINE_FAILED", true},
		{"add_recordings", "POST", "/recordings", `{"scheme":"http","host":"target.test","port":80}`, "GET_FAILED", true},
		{"edit", "POST", "", `{"name":"updated"}`, "GET_FAILED", true},
	} {
		for _, scenario := range []struct {
			name, id, errorCode, message string
			status, calls                int
		}{
			{"invalid", "invalid", "INVALID_ID", "id must be a valid UUID", 400, 0},
			{"missing", campaignID, "NOT_FOUND", "campaign not found", 404, 1},
			{"storage_failure", campaignID, route.errorCode, "internal server error", 500, 1},
		} {
			t.Run(route.name+"/"+scenario.name, func(t *testing.T) {
				calls := 0
				srv := newTestServer(t, func(cfg *testServerConfig) {
					cfg.Campaigns = &mockCampaignStore{getByIDFn: func(ctx context.Context, id string) (*model.Campaign, error) {
						calls++
						if id != campaignID || ctx.Value(contextKey{}) != "retained" {
							t.Fatal("campaign lookup lost its ID or request context")
						}
						if _, bounded := ctx.Deadline(); bounded != route.bounded {
							t.Fatalf("lookup deadline present = %v, want %v", bounded, route.bounded)
						}
						if scenario.name == "storage_failure" {
							return &model.Campaign{ID: id}, errors.New("private storage detail")
						}
						return nil, nil
					}}
				})
				req := httptest.NewRequest(route.method, "/api/v1/campaigns/"+scenario.id+route.suffix, strings.NewReader(route.body))
				req = req.WithContext(context.WithValue(req.Context(), contextKey{}, "retained"))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("X-Request-ID", "refactor-contract")
				response := httptest.NewRecorder()
				srv.router.ServeHTTP(response, req)
				var payload struct {
					Error     string `json:"error"`
					Message   string `json:"message"`
					RequestID string `json:"request_id"`
				}
				if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
					t.Fatal(err)
				}
				if response.Code != scenario.status || calls != scenario.calls || payload.Error != scenario.errorCode || payload.Message != scenario.message || payload.RequestID != "refactor-contract" {
					t.Fatalf("lookup contract changed: status=%d calls=%d body=%s", response.Code, calls, response.Body.String())
				}
				if response.Header().Get("Content-Type") != "application/json; charset=utf-8" {
					t.Fatal("lookup failure was not returned as a JSON error")
				}
			})
		}
	}
}
