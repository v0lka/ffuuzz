package operations

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// Reserved stop capacity remains bounded, idempotent and owned by service shutdown.
func TestStopOperationCapacityAndShutdown(t *testing.T) {
	s := NewEphemeral(Config{})
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	started := make(chan struct{}, 8)
	var first *Operation
	for i := range 8 {
		o, err := s.Submit(context.Background(), fmt.Sprint("stop-", i), "stop_grpc_campaign", nil, func(ctx context.Context) (string, error) {
			started <- struct{}{}
			<-ctx.Done()
			return "", ctx.Err()
		})
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = o
		}
	}
	for range 8 {
		select {
		case <-started:
		case <-time.After(3 * time.Second):
			t.Fatal("reserved stop work did not start")
		}
	}
	again, err := s.Submit(context.Background(), "stop-0", "stop_grpc_campaign", nil, func(context.Context) (string, error) {
		t.Error("duplicate stop executed")
		return "", nil
	})
	if err != nil || again.ID != first.ID {
		t.Fatal(again, err)
	}
	extra, err := s.Submit(context.Background(), "extra-stop", "stop_campaign", nil, func(context.Context) (string, error) {
		t.Error("stop capacity is unbounded")
		return "", nil
	})
	if err != nil || extra.Status != "FAILED" || extra.ErrorCode != "BUSY" {
		t.Fatal(extra, err)
	}
	// Occupied reserved slots do not consume ordinary operation capacity.
	normal, err := s.Submit(context.Background(), "ordinary", "test", nil, func(context.Context) (string, error) { return "done", nil })
	if err != nil {
		t.Fatal(err)
	}
	if done := awaitGRPCOperation(t, s, normal.ID); done.Status != "COMPLETED" {
		t.Fatal(done)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := s.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if done := awaitGRPCOperation(t, s, first.ID); done.Status != "FAILED" || done.ErrorCode != "CANCELED" {
		t.Fatal("shutdown lost reserved stop completion", done)
	}
}
