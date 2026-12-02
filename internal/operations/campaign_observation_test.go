package operations

import (
	"context"
	"errors"
	"testing"
	"time"

	"ffuuzz/internal/model"
)

type observedCampaignStore struct {
	CampaignStore
	row model.Campaign
	err error
}

func (s *observedCampaignStore) GetByID(context.Context, string) (*model.Campaign, error) {
	row := s.row
	return &row, s.err
}

// A fast run may already be terminal; commands must preserve observed dates and counters.
func TestCampaignReadsObservePersistedCommandState(t *testing.T) {
	for _, start := range []bool{false, true} {
		for _, terminal := range []bool{false, true} {
			t.Run(map[bool]string{false: "stop", true: "start"}[start]+map[bool]string{false: "/active", true: "/terminal"}[terminal], func(t *testing.T) {
				before, _ := (actionCampaignStore{}).GetByID(context.Background(), canonicalCampaignID)
				if !start {
					before.Status = model.CampaignRunning
				}
				store := &observedCampaignStore{row: *before}
				now := time.Now()
				runner := &commandRunner{transition: func(status model.CampaignStatus) {
					store.row.Status, store.row.StartedAt, store.row.UpdatedAt, store.row.TestsDone = status, &now, now, 17
					if terminal {
						store.row.Status, store.row.FinishedAt = model.CampaignFinished, &now
					}
				}}
				s := NewEphemeral(Config{Campaigns: store, Runner: runner})
				defer func() { _ = s.Close(context.Background()) }()
				command := s.SubmitCampaignStop
				if start {
					command = s.SubmitCampaignStart
				}
				ctx := context.Background()
				receipt, err := command(ctx, CampaignAction{CampaignID: canonicalCampaignID, RequestKey: "observe"})
				if err != nil {
					t.Fatal(err)
				}
				if done := awaitGRPCOperation(t, s, receipt.ID); done.Status != "COMPLETED" {
					t.Fatal("command failed", done)
				}
				got, err := s.Campaign(ctx, canonicalCampaignID)
				if err != nil || got.Status != store.row.Status || got.StartedAt != store.row.StartedAt || got.FinishedAt != store.row.FinishedAt || got.TestsDone != 17 || !got.UpdatedAt.Equal(now) {
					t.Fatal("command fabricated state instead of observing the runner", got, err)
				}
			})
		}
	}
}

// A failed read does not invalidate the receipt or repeat its effect.
func TestSubmittedCampaignStartDoesNotDependOnObservation(t *testing.T) {
	ctx := context.Background()
	before, _ := (actionCampaignStore{}).GetByID(ctx, canonicalCampaignID)
	store := &observedCampaignStore{row: *before}
	unavailable := errors.New("read unavailable after start")
	runner := &commandRunner{transition: func(model.CampaignStatus) { store.err = unavailable }}
	s := NewEphemeral(Config{Campaigns: store, Runner: runner})
	defer func() { _ = s.Close(ctx) }()
	in := CampaignAction{CampaignID: canonicalCampaignID, RequestKey: "start-observation-test"}
	receipt, err := s.SubmitCampaignStart(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if done := awaitGRPCOperation(t, s, receipt.ID); done.Status != "COMPLETED" {
		t.Fatal("successful start produced a failed receipt", done)
	}
	if _, err := s.Campaign(ctx, canonicalCampaignID); !errors.Is(err, unavailable) {
		t.Fatal("expected the separate read to fail", err)
	}
	retry, err := s.SubmitCampaignStart(ctx, in)
	if err != nil || retry.ID != receipt.ID || retry.Status != "COMPLETED" || runner.started != 1 {
		t.Fatal("failed read changed the accepted operation", retry, err, runner.started)
	}
}
