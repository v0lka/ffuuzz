package completion

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestRetryRetainsOutcomeAndReportsOutageOnce(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	attempts, notifications := 0, 0
	err := Retry(ctx, func(write context.Context) error {
		if write.Err() != nil {
			t.Fatal(write.Err())
		}
		attempts++
		if attempts < 3 {
			return errors.New("storage offline")
		}
		return nil
	}, func(error) { notifications++ })
	if err != nil || attempts != 3 || notifications != 1 {
		t.Fatal(err, attempts, notifications)
	}
}

func TestRetryStopsOnDomainConflictOrDrainCancellation(t *testing.T) {
	conflict := errors.New("outcome already fenced")
	attempts := 0
	if err := Retry(context.Background(), func(context.Context) error { attempts++; return Permanent(conflict) }, nil); !errors.Is(err, conflict) || attempts != 1 {
		t.Fatal(err, attempts)
	}
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- Retry(ctx, func(write context.Context) error { close(started); <-write.Done(); return write.Err() }, nil)
	}()
	<-started
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("drain cancellation was ignored")
	}
}
