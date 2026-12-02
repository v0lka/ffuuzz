package operations

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"ffuuzz/internal/model"
)

// The startup fixture models the engine's early STARTING transition and cancellation.
type interruptibleCampaign struct {
	CampaignStore
	mu      sync.Mutex
	status  model.CampaignStatus
	entered chan struct{}
	cancel  context.CancelFunc
}

func (f *interruptibleCampaign) GetByID(ctx context.Context, id string) (*model.Campaign, error) {
	c, err := (actionCampaignStore{}).GetByID(ctx, id)
	f.mu.Lock()
	c.Status = f.status
	f.mu.Unlock()
	return c, err
}

func (f *interruptibleCampaign) StartCampaign(ctx context.Context, _ *model.Campaign) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	f.mu.Lock()
	f.cancel, f.status = cancel, model.CampaignStarting
	f.mu.Unlock()
	close(f.entered)
	<-ctx.Done()
	f.mu.Lock()
	f.status = model.CampaignStopped
	f.mu.Unlock()
	return ctx.Err()
}

func (f *interruptibleCampaign) StopCampaign(context.Context, string) error {
	f.mu.Lock()
	cancel := f.cancel
	f.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return nil
}

// A same-campaign stop must interrupt startup while preserving edit serialization.
func TestStopCampaignInterruptsPreparationBeforeLifecycleLock(t *testing.T) {
	f := &interruptibleCampaign{status: model.CampaignCreated, entered: make(chan struct{})}
	s := NewEphemeral(Config{Campaigns: f, Runner: f})
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	id := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	started, err := s.SubmitCampaignStart(context.Background(), CampaignAction{CampaignID: id, RequestKey: "start"})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-f.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("startup did not begin")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	stopped, err := s.SubmitCampaignStop(ctx, CampaignAction{CampaignID: strings.ToUpper(id), RequestKey: "stop"})
	if err != nil {
		t.Fatal(err)
	}
	if done := awaitGRPCOperation(t, s, stopped.ID); done.Status != "COMPLETED" {
		t.Fatal("stop waited behind preparation or lost its result", done)
	}
	if done := awaitGRPCOperation(t, s, started.ID); done.Status != "FAILED" || done.ErrorCode != "CANCELED" {
		t.Fatal("preparation was not canceled", done)
	}
	c, err := s.Campaign(ctx, id)
	if err != nil || c.Status != model.CampaignStopped {
		t.Fatal("persisted campaign did not stop", c, err)
	}
}
