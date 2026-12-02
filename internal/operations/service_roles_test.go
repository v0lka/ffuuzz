package operations

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/model"
)

// Focused calls and the compatibility facade must share durable job identity.
func TestFocusedServiceAndFacadeShareAcceptedJob(t *testing.T) {
	in := grpcAction()
	started, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	var calls atomic.Int32
	s := grpcService(in, grpcRunnerFake{run: func(ctx context.Context) (*model.GRPCReplayResult, error) {
		calls.Add(1)
		close(started)
		select {
		case <-release:
			return &model.GRPCReplayResult{}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}}, nil)
	replays := s.GRPCService
	t.Cleanup(func() {
		unblock()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := s.Close(ctx); err != nil {
			t.Error(err)
		}
	})

	// Accepted replay outlives the request that reached the focused service.
	caller, cancelCaller := context.WithCancel(context.Background())
	defer cancelCaller()
	first, err := replays.StartGRPCReplay(caller, in)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("focused service did not start replay")
	}
	cancelCaller()
	again, err := s.StartGRPCReplay(context.Background(), in)
	if err != nil || again.ID != first.ID {
		t.Fatalf("facade did not reuse focused receipt: %v, %v", again, err)
	}
	shared, err := s.SubmitResult(context.Background(), in.RequestKey, "replay_grpc", in, func(context.Context) (string, any, error) {
		t.Error("the shared coordinator accepted duplicate work")
		return "", nil, nil
	})
	if err != nil || shared.ID != first.ID {
		t.Fatalf("focused service has a separate coordinator: %v, %v", shared, err)
	}
	unblock()
	if done := awaitGRPCOperation(t, s, first.ID); done.Status != "COMPLETED" || calls.Load() != 1 {
		t.Fatalf("accepted job changed after caller cancellation: %+v, calls=%d", done, calls.Load())
	}
}

// The facade fences and waits for work accepted through a focused service.
func TestFocusedServiceSharesShutdownAndCompletion(t *testing.T) {
	in := grpcAction()
	started, canceled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	s := grpcService(in, grpcRunnerFake{run: func(ctx context.Context) (*model.GRPCReplayResult, error) {
		close(started)
		<-ctx.Done()
		close(canceled)
		<-release
		return nil, ctx.Err()
	}}, nil)
	replays := s.GRPCService
	t.Cleanup(func() {
		unblock()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := s.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	if _, err := replays.StartGRPCReplay(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("focused service did not start replay")
	}
	s.BeginShutdown()
	select {
	case <-canceled:
	case <-time.After(3 * time.Second):
		t.Fatal("facade shutdown did not cancel focused work")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := s.Close(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Close returned before focused work finished: %v", err)
	}
	late := grpcAction()
	late.Request = in.Request
	if _, err := replays.StartGRPCReplay(context.Background(), late); PublicError(err).Code != "UNAVAILABLE" {
		t.Fatalf("focused service accepted work after shutdown: %v", err)
	}
	unblock()
}
