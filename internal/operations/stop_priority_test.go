package operations

import (
	"context"
	"errors"
	"testing"
	"time"

	"ffuuzz/internal/model"
)

// The ordinary read owns the campaign lock while waiting for a data connection.
type waitingCampaignEditStore struct {
	CampaignStore
	CampaignRunReader
	entered chan struct{}
	status  *model.CampaignStatus
}

func (s *waitingCampaignEditStore) wait(ctx context.Context) error {
	close(s.entered)
	<-ctx.Done()
	return ctx.Err()
}

func (s *waitingCampaignEditStore) GetByID(ctx context.Context, _ string) (*model.Campaign, error) {
	return nil, s.wait(ctx)
}

func (s *waitingCampaignEditStore) GetRun(ctx context.Context, _, _ string) (*model.CampaignRun, error) {
	return nil, s.wait(ctx)
}

func (s *waitingCampaignEditStore) CampaignForStop(_ context.Context, id string) (*model.Campaign, error) {
	return &model.Campaign{ID: id, Status: *s.status}, nil
}

// Cancellation must reach an active runner without waiting for a blocked edit's deadline.
func TestStopReleasesLockHeldByBlockedCampaignChange(t *testing.T) {
	for _, kind := range []string{"edit", "add_recordings", "delete_inputs"} {
		t.Run(kind, func(t *testing.T) {
			status := model.CampaignRunning
			store := &waitingCampaignEditStore{entered: make(chan struct{}), status: &status}
			runner := &commandRunner{transition: func(next model.CampaignStatus) { status = next }}
			s := NewEphemeral(Config{Campaigns: store, StopCampaigns: store, Runs: store, Runner: runner})
			defer func() { _ = s.Close(context.Background()) }()
			id := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
			changed := make(chan error, 1)
			go func() {
				var err error
				switch kind {
				case "edit":
					name := "blocked edit"
					_, err = s.EditCampaign(context.Background(), id, EditCampaignInput{Name: &name})
				case "add_recordings":
					_, err = s.AddCampaignRecordings(context.Background(), id, CampaignRecordingFilter{Scheme: "http", Host: "example.test", Port: 80})
				case "delete_inputs":
					err = s.DeleteRunInputs(context.Background(), id, "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb")
				}
				changed <- err
			}()
			select {
			case <-store.entered:
			case <-time.After(time.Second):
				t.Fatal("change did not acquire the lifecycle lock")
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			receipt, err := s.SubmitCampaignStop(ctx, CampaignAction{CampaignID: id, RequestKey: "stop"})
			if err != nil {
				t.Fatal(err)
			}
			if done := awaitGRPCOperation(t, s, receipt.ID); done.Status != "COMPLETED" || runner.stopped != 1 {
				t.Fatal("blocked change prevented stop", done, runner.stopped)
			}
			if err := <-changed; !errors.Is(err, context.Canceled) {
				t.Fatal("change did not report interruption", err)
			}
		})
	}
}
