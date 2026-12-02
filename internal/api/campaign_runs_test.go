package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
)

type runReaderFixture struct {
	campaign, id  string
	limit, offset int
}

func (s *runReaderFixture) ListRuns(_ context.Context, c string, limit, offset int) ([]model.CampaignRun, error) {
	s.limit, s.offset = limit, offset
	return []model.CampaignRun{{ID: s.id, CampaignID: c, Status: model.CampaignFinished, CreatedAt: time.Now().UTC(), Seed: 9223372036854775807, RecordingIDs: []string{}, Config: model.CampaignConfig{Target: model.TargetURL{BaseURL: "https://PRIVATE.invalid"}}}}, nil
}
func (s *runReaderFixture) GetRun(ctx context.Context, c, id string) (*model.CampaignRun, error) {
	if c != s.campaign || id != s.id {
		return nil, nil
	}
	rows, _ := s.ListRuns(ctx, c, 1, 0)
	return &rows[0], nil
}
func (s *runReaderFixture) FindingOccurrences(context.Context, string, int, int) ([]model.FindingOccurrence, error) {
	return []model.FindingOccurrence{}, nil
}

// Public history keeps exact seeds and excludes input secrets; cross-campaign reads fail.
func TestCampaignRunHistoryWireAndOwnership(t *testing.T) {
	c := "11111111-1111-4111-8111-111111111111"
	id := "22222222-2222-4222-8222-222222222222"
	reader := &runReaderFixture{campaign: c, id: id}
	srv := newTestServer(t, func(cfg *testServerConfig) { cfg.Operations = operations.NewEphemeral(operations.Config{Runs: reader}) })
	defer func() { _ = srv.campaignQueries.(*operations.Service).Close(context.Background()) }()
	for _, tc := range []struct {
		path   string
		status int
	}{
		{"/api/v1/campaigns/" + c + "/runs/" + id, 200},
		{"/api/v1/campaigns/33333333-3333-4333-8333-333333333333/runs/" + id, 404},
		{"/api/v1/campaigns/not-an-id/runs/" + id, 400},
	} {
		w := httptest.NewRecorder()
		srv.router.ServeHTTP(w, httptest.NewRequest("GET", tc.path, nil))
		if w.Code != tc.status {
			t.Fatal(tc.path, w.Code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), "PRIVATE") {
			t.Fatal("private configuration leaked")
		}
		if w.Code == 200 {
			var run model.CampaignRun
			if err := json.Unmarshal(w.Body.Bytes(), &run); err != nil || run.Seed != 9223372036854775807 {
				t.Fatal(run, err)
			}
		}
	}
}
