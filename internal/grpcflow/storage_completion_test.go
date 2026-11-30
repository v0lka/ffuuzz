package grpcflow

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"ffuuzz/internal/model"
	"github.com/lib/pq"
)

// Physical failures retain the frozen result until the service's bounded drain expires.
func TestPhysicalStorageOutageBoundsShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		base, history, target, in := fixture(t)
		service := New(history, base.schemas, target)
		t.Cleanup(func() { _ = service.Close(context.Background()) })
		in.MaxRPCs = 3
		entered := make(chan struct{})
		var first sync.Once
		var attempts, notifications atomic.Int32
		var frozen []byte
		service.OnError = func(error) { notifications.Add(1) }
		service.history = &lifecycleHistory{memoryHistory: history, save: func(_ context.Context, row model.GRPCObject) error {
			if row.Kind != "campaign" || row.Status == "RUNNING" {
				return nil
			}
			if attempts.Add(1) == 1 {
				frozen = bytes.Clone(row.Data)
			} else if !bytes.Equal(frozen, row.Data) {
				t.Error("terminal outcome changed while storage was unavailable")
			}
			first.Do(func() { close(entered) })
			return &pq.Error{Code: "53100", Message: "PRIVATE_DISK_DETAIL"}
		}}
		started, err := service.Start(context.Background(), in)
		if err != nil {
			t.Fatal(err)
		}
		waitLifecycle(t, entered)
		ctx, cancel := context.WithTimeout(context.Background(), 7*time.Second)
		defer cancel()
		if err := service.Close(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("physical outage was reported as successful completion", err)
		}
		service.mu.Lock()
		jobs := len(service.jobs)
		service.mu.Unlock()
		select {
		case <-service.done:
		default:
			t.Fatal("shutdown did not join retained completion")
		}
		row, err := service.Campaign(context.Background(), started.ID)
		if err != nil || row.Status != "RUNNING" || attempts.Load() < 2 || notifications.Load() != 1 || target.calls.Load() != 3 || jobs != 0 {
			t.Fatal("outage lost retry ownership or repeated RPCs", row, err, attempts.Load(), notifications.Load(), target.calls.Load(), jobs)
		}
	})
}

// Proven domain rejections remain finite and do not occupy completion capacity forever.
func TestCompletionKnownStorageRejectionsReleaseJob(t *testing.T) {
	for _, rejection := range []struct {
		name string
		err  error
	}{
		{"logical_quota", model.ErrStorageLimit},
		{"missing_parent", model.ErrGRPCNotFound},
	} {
		t.Run(rejection.name, func(t *testing.T) {
			service, history, target, in := fixture(t)
			in.MaxRPCs = 3
			entered := make(chan struct{})
			var first sync.Once
			var attempts, notifications atomic.Int32
			service.OnError = func(error) { notifications.Add(1) }
			service.history = &lifecycleHistory{memoryHistory: history, save: func(_ context.Context, row model.GRPCObject) error {
				if row.Kind != "campaign" || row.Status == "RUNNING" {
					return nil
				}
				attempts.Add(1)
				first.Do(func() { close(entered) })
				return rejection.err
			}}
			if _, err := service.Start(context.Background(), in); err != nil {
				t.Fatal(err)
			}
			waitLifecycle(t, entered)
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			if err := service.Close(ctx); err != nil {
				t.Fatal("known rejection retained the completion lane", err)
			}
			service.mu.Lock()
			jobs := len(service.jobs)
			service.mu.Unlock()
			if attempts.Load() != 1 || notifications.Load() != 1 || target.calls.Load() != 3 || jobs != 0 {
				t.Fatal("known rejection changed finite completion", attempts.Load(), notifications.Load(), target.calls.Load(), jobs)
			}
		})
	}
}
