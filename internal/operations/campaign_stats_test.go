package operations

import (
	"context"
	"ffuuzz/internal/model"
	"testing"
	"time"
)

type rateCampaignStore struct {
	CampaignStore
	campaign model.Campaign
}

func (s rateCampaignStore) GetByID(context.Context, string) (*model.Campaign, error) {
	c := s.campaign
	return &c, nil
}

type rateFindingStore struct{ FindingStore }

func (rateFindingStore) CountByType(context.Context, string) (map[model.FindingType]int, error) {
	return map[model.FindingType]int{}, nil
}

// Latest-run speed must not count historical tests after restart.
func TestCampaignStatsUseRunCounterBaseline(t *testing.T) {
	start := time.Unix(1700000000, 0)
	end := start.Add(10 * time.Second)
	c := model.Campaign{ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", Status: model.CampaignFinished, TestsDone: 1050, RunTestsStart: 1000, StartedAt: &start, FinishedAt: &end}
	s := NewEphemeral(Config{Campaigns: rateCampaignStore{campaign: c}, Findings: rateFindingStore{}})
	defer func() { _ = s.Close(context.Background()) }()
	result, err := s.CampaignStatus(context.Background(), c.ID)
	if err != nil || result.Stats.TestsPerSec != 5 || result.Stats.TestsTotal != 1050 {
		t.Fatalf("wrong restart rate: %+v %v", result, err)
	}
}

func TestServiceRequiresExplicitPersistence(t *testing.T) {
	if s, err := New(Config{}); err == nil || s != nil {
		t.Fatal("missing ledger silently accepted")
	}
}

func TestProductionServiceRejectsEphemeralReceipts(t *testing.T) {
	if s, err := New(Config{Ledger: NewMemoryLedger()}); err == nil || s != nil {
		t.Fatal("ephemeral ledger accepted by production constructor")
	}
}
