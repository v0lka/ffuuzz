package model

import (
	"context"
	"testing"
)

func TestFrozenCampaignBindingOwnsSelectionAcrossDetachedObserver(t *testing.T) {
	observer, disconnect := context.WithCancel(context.Background())
	input := FrozenCampaignInput{CampaignID: "campaign", RecordingIDs: []string{"recording"}, Targets: []FrozenMutationTarget{{RecordingID: "recording", ExchangeIndex: 1}}}
	bound := WithFrozenCampaignInput(observer, input)
	input.RecordingIDs[0] = "changed"
	input.Targets[0].ExchangeIndex = 9
	detached := CopyFrozenCampaignInput(context.Background(), bound)
	disconnect()
	if detached.Err() != nil {
		t.Fatal("frozen metadata inherited observer cancellation")
	}
	first, exists := FrozenCampaignInputFromContext(detached)
	if !exists || first.RecordingIDs[0] != "recording" || first.Targets[0].ExchangeIndex != 1 {
		t.Fatal("frozen selection changed", first)
	}
	first.RecordingIDs[0], first.Targets[0].ExchangeIndex = "changed-again", 7
	second, _ := FrozenCampaignInputFromContext(detached)
	if second.RecordingIDs[0] != "recording" || second.Targets[0].ExchangeIndex != 1 {
		t.Fatal("an observer modified the context selection", second)
	}
}
