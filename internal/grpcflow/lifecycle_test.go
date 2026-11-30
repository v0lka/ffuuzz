package grpcflow

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"ffuuzz/internal/model"
)

// The hook blocks external storage without borrowing the history data lock.
type lifecycleHistory struct {
	*memoryHistory
	save func(context.Context, model.GRPCObject) error
}

func (h *lifecycleHistory) Save(ctx context.Context, row model.GRPCObject) error {
	if h.save != nil {
		if err := h.save(ctx, row); err != nil {
			return err
		}
	}
	return h.memoryHistory.Save(ctx, row)
}

func waitLifecycle(t *testing.T, signal <-chan struct{}) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(2 * time.Second):
		t.Fatal("gRPC lifecycle event timed out")
	}
}

// Stop and shutdown must remain responsive during an unrelated startup write.
func TestPendingStartupDoesNotBlockStopOrShutdown(t *testing.T) {
	for _, action := range []string{"stop", "close"} {
		t.Run(action, func(t *testing.T) {
			s, history, target, in := fixture(t)
			target.block, target.entered = true, make(chan struct{})
			active, err := s.Start(context.Background(), in)
			if err != nil {
				t.Fatal(err)
			}
			waitLifecycle(t, target.entered)

			entered, release := make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			t.Cleanup(unblock)
			var pendingID string
			s.history = &lifecycleHistory{memoryHistory: history, save: func(_ context.Context, row model.GRPCObject) error {
				if row.Kind == "campaign" && row.Status == "RUNNING" && row.ID != active.ID {
					pendingID = row.ID
					close(entered)
					<-release // Model a store which acknowledges a commit after cancellation.
				}
				return nil
			}}
			started := make(chan error, 1)
			go func() { _, err := s.Start(context.Background(), in); started <- err }()
			waitLifecycle(t, entered)
			ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
			defer cancel()
			controlled := make(chan error, 1)
			go func() {
				if action == "stop" {
					_, err := s.Stop(ctx, strings.ToUpper(active.ID))
					controlled <- err
				} else {
					controlled <- s.Close(ctx)
				}
			}()
			select {
			case err := <-controlled:
				if action == "stop" && err != nil || action == "close" && !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("unexpected control result: %v", err)
				}
			case <-time.After(2 * time.Second):
				unblock()
				t.Fatal("startup storage blocked campaign control")
			}
			if ended := waitCampaign(t, s, active.ID); ended.Status != "STOPPED" {
				t.Fatal("active replay was not canceled", ended)
			}
			if action == "stop" {
				// Stop the pending reservation too; its row need not be visible yet.
				_, err := s.Stop(context.Background(), strings.ToUpper(pendingID))
				if err != nil && !errors.Is(err, model.ErrGRPCNotFound) {
					t.Fatal(err)
				}
			}
			unblock()
			select {
			case err := <-started:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("canceled startup was accepted: %v", err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("startup did not finish after its store returned")
			}
			pending, err := s.Campaign(context.Background(), pendingID)
			wantReason := model.RunUserStopped
			if action == "close" {
				wantReason = model.RunRuntimeShutdown
			}
			if err != nil || pending.Status != "STOPPED" || pending.CompletionReason != wantReason || target.calls.Load() != 1 {
				t.Fatal("late commit started traffic or lost terminal state", pending, err, target.calls.Load())
			}
		})
	}
}

// Pending starts consume the same finite slots as accepted campaigns.
func TestPendingStartupReservesCapacityAndJoinsShutdown(t *testing.T) {
	s, history, target, in := fixture(t)
	entered := make(chan struct{}, 4)
	s.history = &lifecycleHistory{memoryHistory: history, save: func(ctx context.Context, row model.GRPCObject) error {
		if row.Kind == "campaign" && row.Status == "RUNNING" {
			entered <- struct{}{}
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	}}
	results := make(chan error, 4)
	for range 4 {
		go func() { _, err := s.Start(context.Background(), in); results <- err }()
	}
	for range 4 {
		waitLifecycle(t, entered)
	}
	if _, err := s.Start(context.Background(), in); !errors.Is(err, model.ErrResourceLimit) {
		t.Fatal("pending starts escaped campaign admission", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := s.Close(ctx); err != nil {
		t.Fatal("shutdown did not join cooperative startups", err)
	}
	for range 4 {
		if err := <-results; !errors.Is(err, context.Canceled) {
			t.Fatal("shutdown accepted a startup", err)
		}
	}
	if target.calls.Load() != 0 {
		t.Fatal("canceled startup sent RPCs")
	}
}
