package operations

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// Shutdown must cancel and fence admission even while final persistence waits.
func TestBeginShutdownDoesNotWaitForAcceptedWork(t *testing.T) {
	s := NewEphemeral(Config{})
	started, canceled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	t.Cleanup(func() {
		unblock()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := s.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	_, err := s.Submit(context.Background(), "shutdown-job", "test", nil, func(ctx context.Context) (string, error) {
		close(started)
		<-ctx.Done()
		close(canceled)
		<-release
		return "", ctx.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("job did not start")
	}
	s.BeginShutdown()
	s.BeginShutdown()
	select {
	case <-canceled:
	case <-time.After(3 * time.Second):
		t.Fatal("cancellation was not delivered")
	}
	_, err = s.Submit(context.Background(), "late-job", "test", nil, func(context.Context) (string, error) {
		t.Error("new work started after shutdown admission closed")
		return "", nil
	})
	if err == nil || PublicError(err).Code != "UNAVAILABLE" {
		t.Fatalf("late work accepted: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := s.Close(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Close did not await accepted work: %v", err)
	}
	unblock()
}
