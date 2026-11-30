package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
)

func TestPaginationPreservesRESTDefaultsAndRejectsNegativeBounds(t *testing.T) {
	for _, test := range []struct {
		query                 string
		status, limit, offset int
	}{
		{"", 204, 50, 0}, {"?limit=10&offset=20", 204, 10, 20},
		{"?limit=0", 204, 50, 0}, {"?limit=5000", 204, 50, 0},
		{"?offset=2000000", 204, 50, 1000000},
		{"?limit=bad&offset=bad", 204, 50, 0},
		{"?limit=-1", 400, 0, 0}, {"?offset=-1", 400, 0, 0},
	} {
		for _, route := range []string{"/recordings", "/campaigns", "/findings"} {
			t.Run(route+test.query, func(t *testing.T) {
				calls := 0
				check := func(limit, offset int) {
					t.Helper()
					calls++
					if limit != test.limit || offset != test.offset || operations.ValidatePage(limit, offset) != nil {
						t.Fatalf("invalid storage page: %d %d", limit, offset)
					}
				}
				srv := newTestServer(t, func(cfg *testServerConfig) {
					cfg.Recordings = &mockRecordingStore{listFn: func(_ context.Context, limit, offset int, _, _ string) ([]model.RecordingSession, error) {
						check(limit, offset)
						return nil, nil
					}}
					cfg.Campaigns = &mockCampaignStore{listFn: func(_ context.Context, _ string, limit, offset int) ([]model.Campaign, error) {
						check(limit, offset)
						return nil, nil
					}}
					cfg.Findings = &mockFindingStore{listAllFn: func(_ context.Context, _, _, _ string, _ *time.Time, limit, offset int) ([]model.Finding, error) {
						check(limit, offset)
						return nil, nil
					}}
				})
				defer func() { _ = srv.Shutdown(context.Background()) }()
				response := httptest.NewRecorder()
				req := httptest.NewRequest("GET", "/api/v1"+route+test.query, nil)
				req.Header.Set("X-Request-ID", "pagination-contract")
				srv.router.ServeHTTP(response, req)
				wantCalls := 1
				if test.status == 400 {
					wantCalls = 0
				}
				if response.Code != test.status || calls != wantCalls {
					t.Fatal(response.Code, calls, response.Body.String())
				}
				if test.status == 400 {
					var body struct {
						Error     string `json:"error"`
						RequestID string `json:"request_id"`
					}
					if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || body.Error != "INVALID_PAGE" || body.RequestID != "pagination-contract" {
						t.Fatal("pagination error contract changed", response.Body.String(), err)
					}
				}
			})
		}
	}
}
