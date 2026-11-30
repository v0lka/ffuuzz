package api

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/model"
)

func TestSSEPreflightDeadlineReleasesObserver(t *testing.T) {
	s := newTestServer(t, func(c *testServerConfig) {
		c.Campaigns = &mockCampaignStore{getByIDFn: func(ctx context.Context, _ string) (*model.Campaign, error) {
			deadline, ok := ctx.Deadline()
			if !ok || time.Until(deadline) > 2*time.Second {
				t.Error("preflight has no server read budget")
				return nil, context.DeadlineExceeded
			}
			<-ctx.Done()
			return nil, ctx.Err()
		}}
	})
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/campaigns/11111111-1111-1111-1111-111111111111/stream", nil))
	if w.Code != 504 || !strings.Contains(w.Body.String(), "TIMEOUT") || len(s.streamSlots) != 0 || w.Header().Get("Content-Type") == "text/event-stream" {
		t.Fatal(w.Code, w.Body.String(), len(s.streamSlots))
	}
}

type preflightContextSpy struct {
	campaignQueries
	lookup, statistics context.Context
	independent        bool
}

func (s *preflightContextSpy) Campaign(ctx context.Context, id string) (*model.Campaign, error) {
	s.lookup = ctx
	return &model.Campaign{ID: id}, nil
}

func (s *preflightContextSpy) CampaignStatistics(ctx context.Context, id string) (*model.CampaignStats, error) {
	s.statistics = ctx
	s.independent = s.lookup.Err() == context.Canceled && ctx.Err() == nil
	return &model.CampaignStats{CampaignID: id, Status: model.CampaignFinished}, nil
}

func TestSSEPreflightContextDoesNotOwnStatistics(t *testing.T) {
	s := newTestServer(t)
	spy := &preflightContextSpy{campaignQueries: s.campaignQueries}
	s.campaignQueries = spy
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/campaigns/11111111-1111-1111-1111-111111111111/stream", nil))
	if spy.lookup == nil || spy.statistics == nil || !spy.independent || !strings.Contains(w.Body.String(), "event: done") {
		t.Fatal("preflight cancellation ended the stream", w.Body.String())
	}
}
