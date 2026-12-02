package operations

import (
	"context"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/traffic"
)

type guardedCampaignRunner struct {
	commandRunner
	started chan context.Context
}

func (r *guardedCampaignRunner) StartCampaign(ctx context.Context, _ *model.Campaign) error {
	r.started <- ctx
	<-ctx.Done()
	return ctx.Err()
}

func TestAcceptedCampaignPreservesTaskGuardWithoutObserverCancellation(t *testing.T) {
	task, stopTask := context.WithCancel(context.Background())
	defer stopTask()
	observer, disconnect := context.WithCancel(context.Background())
	defer disconnect()
	guard := &traffic.HTTPGuard{Context: task}
	runner := &guardedCampaignRunner{started: make(chan context.Context, 1)}
	s := NewEphemeral(Config{Campaigns: commandCampaignStore{status: model.CampaignCreated}, Runner: runner})
	defer func() { _ = s.Close(context.Background()) }()
	receipt, err := s.SubmitCampaignStart(traffic.WithHTTPGuard(observer, guard), CampaignAction{CampaignID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", RequestKey: "guarded-start"})
	if err != nil {
		t.Fatal(err)
	}
	var work context.Context
	select {
	case work = <-runner.started:
	case <-time.After(time.Second):
		t.Fatal("accepted preparation did not start")
	}
	disconnect()
	if work.Err() != nil || traffic.HTTPGuardFromContext(work) != guard {
		t.Fatal("accepted work lost trusted guard or inherited observer disconnect")
	}
	stopTask()
	select {
	case <-work.Done():
	case <-time.After(time.Second):
		t.Fatal("task Stop did not cancel detached preparation")
	}
	if done := awaitGRPCOperation(t, s, receipt.ID); done.Status != "FAILED" || done.ErrorCode != "CANCELED" {
		t.Fatal("lost cancellation receipt", done)
	}
}
