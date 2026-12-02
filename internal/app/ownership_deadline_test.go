package app

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestSlowOwnershipChecksDoNotRaceAnObserverDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := testComponents()
		var probes atomic.Int32
		c.Ownership = func(ctx context.Context) error {
			if _, hasDeadline := ctx.Deadline(); hasDeadline {
				t.Error("runtime introduced a second ownership deadline")
			}
			select {
			case <-time.After(1500 * time.Millisecond):
				probes.Add(1)
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		r, err := New(c, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- r.Run(ctx) }()
		time.Sleep(5 * time.Second)
		if probes.Load() < 2 {
			t.Fatal("slow ownership checks did not complete", probes.Load())
		}
		select {
		case err := <-done:
			t.Fatal("healthy runtime stopped", err)
		default:
		}
		cancel()
		if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	})
}
