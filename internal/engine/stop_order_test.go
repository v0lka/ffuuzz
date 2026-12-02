package engine

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"ffuuzz/internal/model"
)

// Storage may ignore cancellation temporarily; target work still stops immediately.
func TestCampaignStopCancelsBeforeStatusPersistence(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store := &mockCampaignStore{updateStatusFn: func(context.Context, string, model.CampaignStatus, model.CampaignStatus) (bool, error) {
		close(entered)
		<-release
		return false, errors.New("status storage unavailable")
	}}
	e := NewEngine(store, &mockFindingStore{}, &mockArtifactStore{}, nil, "", zerolog.Nop())
	e.running["campaign"] = &campaignRuntime{cancel: func(error) { cancel() }}
	stopped := make(chan error, 1)
	go func() { stopped <- e.StopCampaign(context.Background(), "campaign") }()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("status update did not start")
	}
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Error("active work was not canceled while the status write waited")
	}
	unblock()
	select {
	case err := <-stopped:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("stop did not return after persistence completed")
	}
}
