package operations

import (
	"context"
	"ffuuzz/internal/model"
	"testing"
)

type pausedHistoryRepeater struct{}

func (pausedHistoryRepeater) RepeatCampaignRun(context.Context, *model.Campaign, string) error {
	return model.ErrMLPaused
}
func TestRepeatPreservesMLPausedReason(t *testing.T) {
	s := NewEphemeral(Config{MLPaused: true, Campaigns: actionCampaignStore{}, RunRepeater: pausedHistoryRepeater{}})
	defer func() { _ = s.Close(context.Background()) }()
	err := s.repeatRun(context.Background(), "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb")
	if err == nil || PublicError(err).Code != "ML_PAUSED" {
		t.Fatalf("retained ML run refusal reason: want ML_PAUSED, got %s", PublicError(err).Code)
	}
}
