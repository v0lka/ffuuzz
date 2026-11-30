package operations

import (
	"context"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/traffic"
)

func TestAcceptedCampaignRetainsFrozenInputsAcrossObserverDisconnect(t *testing.T) {
	task, stop := context.WithCancel(context.Background())
	defer stop()
	observer, disconnect := context.WithCancel(context.Background())
	defer disconnect()
	input := model.FrozenCampaignInput{CampaignID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", RecordingIDs: []string{"recording"}, Targets: []model.FrozenMutationTarget{{RecordingID: "recording", ExchangeIndex: 1}}}
	ctx := model.WithFrozenCampaignInput(traffic.WithHTTPGuard(observer, &traffic.HTTPGuard{Context: task}), input)
	runner := &guardedCampaignRunner{started: make(chan context.Context, 1)}
	s := NewEphemeral(Config{Campaigns: commandCampaignStore{status: model.CampaignCreated}, Runner: runner})
	defer func() { _ = s.Close(context.Background()) }()
	receipt, err := s.SubmitCampaignStart(ctx, CampaignAction{CampaignID: input.CampaignID, RequestKey: "frozen-input-start"})
	if err != nil {
		t.Fatal(err)
	}
	var work context.Context
	select {
	case work = <-runner.started:
	case <-time.After(time.Second):
		t.Fatal("accepted start did not begin")
	}
	disconnect()
	got, exists := model.FrozenCampaignInputFromContext(work)
	if !exists || got.CampaignID != input.CampaignID || len(got.Targets) != 1 || got.Targets[0].ExchangeIndex != 1 || work.Err() != nil {
		t.Fatal("detached preparation lost its frozen input binding", got)
	}
	stop()
	if done := awaitGRPCOperation(t, s, receipt.ID); done.Status != "FAILED" || done.ErrorCode != "CANCELED" {
		t.Fatal("task cancellation was not observed", done)
	}
}
