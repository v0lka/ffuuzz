package operations

import (
	"context"
	"errors"
	"ffuuzz/internal/model"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

type editCommandStore struct {
	actionCampaignStore
	writes atomic.Int32
}

func (s *editCommandStore) Update(context.Context, string, time.Time, model.CampaignEdit) error {
	s.writes.Add(1)
	return nil
}
func (s *editCommandStore) AddRecordingsByFilter(context.Context, string, string, string, int, string) (int, error) {
	s.writes.Add(1)
	return 1, nil
}

// Edits serialize with preparation and yield immediately to an accepted stop.
func TestCampaignEditsWaitForStartAndYieldToStop(t *testing.T) {
	for _, stopping := range []bool{false, true} {
		runner := &editBlockingRunner{entered: make(chan struct{})}
		store := &editCommandStore{}
		s := NewEphemeral(Config{Campaigns: store, Runner: runner})
		id := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
		command := s.startCampaign
		if stopping {
			id = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
			command = s.stopCampaign
		}
		running := make(chan error, 1)
		go func() { err := command(context.Background(), id); running <- err }()
		select {
		case <-runner.entered:
		case <-time.After(2 * time.Second):
			t.Fatal("runner not entered")
		}
		for _, add := range []bool{false, true} {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
			var err error
			if add {
				_, err = s.AddCampaignRecordings(ctx, strings.ToUpper(id), CampaignRecordingFilter{Scheme: "http", Host: "example.test", Port: 80})
			} else {
				name := "updated"
				_, err = s.EditCampaign(ctx, strings.ToUpper(id), EditCampaignInput{Name: &name})
			}
			cancel()
			want := context.DeadlineExceeded
			if stopping {
				want = context.Canceled
			}
			if !errors.Is(err, want) || store.writes.Load() != 0 {
				t.Fatalf("edit escaped lifecycle lock: add=%v stop=%v err=%v", add, stopping, err)
			}
		}
		_ = s.Close(context.Background())
		if err := awaitTaskResult(t, running); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	}
}

type editBlockingRunner struct{ entered chan struct{} }

func (r *editBlockingRunner) wait(ctx context.Context) error {
	close(r.entered)
	<-ctx.Done()
	return ctx.Err()
}
func (r *editBlockingRunner) StartCampaign(ctx context.Context, _ *model.Campaign) error {
	return r.wait(ctx)
}
func (r *editBlockingRunner) StopCampaign(ctx context.Context, _ string) error { return r.wait(ctx) }

// File/SQL writes share a bounded execution budget, including the lifecycle lock wait.
func TestCampaignEditControlHasExecutionDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := NewEphemeral(Config{})
		defer func() { _ = s.Close(context.Background()) }()
		ctx, finish, err := s.editControl(context.Background(), canonicalCampaignID)
		if err != nil {
			t.Fatal(err)
		}
		defer finish()
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) != 10*time.Second {
			t.Fatal("edit has no bounded deadline", deadline)
		}
		// An edit waiting behind it must expire without touching the resource.
		result := make(chan error, 1)
		go func() {
			_, cleanup, err := s.editControl(context.Background(), canonicalCampaignID)
			if cleanup != nil {
				cleanup()
			}
			result <- err
		}()
		if err := <-result; !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("lock wait exceeded edit budget", err)
		}
		// Both edit contexts got their deadline at the same bubble instant, so
		// the queued edit's expiry and this context's cancellation callback are
		// two independently scheduled wakeups at that instant. Block on the
		// cancellation event itself instead of racing the callback ordering.
		<-ctx.Done()
		if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
			t.Fatal("active edit did not expire", ctx.Err())
		}
	})
}
