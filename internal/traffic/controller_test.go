package traffic

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

// Sharing a controller bounds concurrency across unrelated protocol clients.
func TestControllerSharesSlotsAndCloseReleasesWaiters(t *testing.T) {
	c := New(1, 1000)
	release, err := c.Enter(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	waiting := make(chan error, 1)
	go func() { _, err := c.Enter(context.Background()); waiting <- err }()
	if err = c.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-waiting:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("closed admission retained a waiter")
	}
	release()
	release()
	if _, err = c.Acquire(context.Background()); !errors.Is(err, context.Canceled) {
		t.Fatal("closed controller admitted traffic", err)
	}
}

// Campaign and external traffic consume one atomic global permit stream.
func TestControllerPacesCampaignAndExternalProtocolsTogether(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := New(2, 10)
		defer func() { _ = c.Close(context.Background()) }()
		child := NewLimiter(100, c.Limiter())
		defer child.Close()
		if err := child.Acquire(context.Background()); err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		release, err := c.Acquire(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		release()
		if time.Since(start) != 100*time.Millisecond {
			t.Fatal("external protocol bypassed global pacing")
		}
		start = time.Now()
		if err = child.Acquire(context.Background()); err != nil || time.Since(start) != 100*time.Millisecond {
			t.Fatal("campaign bypassed global pacing", err)
		}
	})
}

func TestControllerJoinsFractionalPacingAndCanceledWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := New(2, 10)
		defer func() { _ = c.Close(context.Background()) }()
		child := NewLimiter(0)
		defer child.Close()
		ctx := WithPacing(context.Background(), child, 350*time.Millisecond)
		start := time.Now()
		release, err := c.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		release()
		// A local request still advances the shared stream.
		release, err = c.Acquire(context.Background())
		if err != nil || time.Since(start) != 100*time.Millisecond {
			t.Fatal("child bypassed global pacing", time.Since(start), err)
		}
		release()
		canceled, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
		defer cancel()
		if _, err := c.Acquire(canceled); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("child wait ignored cancellation", err)
		}
		if c.active != 0 {
			t.Fatal("canceled pacing retained admission")
		}
		release, err = c.Acquire(ctx)
		if err != nil || time.Since(start) != 350*time.Millisecond {
			t.Fatal("fractional interval changed or canceled wait spent a permit", time.Since(start), err)
		}
		release()
	})
}

// A slow local pacer must not reserve the only slot needed by another protocol.
func TestPacingWaitDoesNotOccupyNetworkCapacity(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := New(1, 1000)
		defer func() { _ = c.Close(context.Background()) }()
		local := NewLimiter(1)
		defer local.Close()
		ctx := WithPacing(context.Background(), local, 0)
		release, err := c.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		release()
		waiting := make(chan time.Time, 1)
		go func() {
			release, err := c.Acquire(ctx)
			if err == nil {
				release()
			}
			waiting <- time.Now()
		}()
		synctest.Wait()
		if c.active != 0 {
			t.Fatal("local pacing occupied a global slot")
		}
		start := time.Now()
		release, err = c.Acquire(context.Background())
		if err != nil || time.Since(start) != time.Millisecond {
			t.Fatal("unrelated request starved", time.Since(start), err)
		}
		release()
		if elapsed := (<-waiting).Sub(start); elapsed != time.Second {
			t.Fatal("local spacing changed", elapsed)
		}
	})
}

// Waiting for capacity consumes no permits and cannot accumulate a pacing burst.
func TestCapacityWaitRetainsPacingAndCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := New(1, 10)
		defer func() { _ = c.Close(context.Background()) }()
		held, err := c.Enter(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		canceled, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		if _, err := c.Acquire(canceled); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
		first := make(chan time.Time, 1)
		go func() {
			release, err := c.Acquire(context.Background())
			if err == nil {
				release()
			}
			first <- time.Now()
		}()
		synctest.Wait()
		time.Sleep(time.Second)
		held()
		at := <-first
		release, err := c.Acquire(context.Background())
		if err != nil || time.Since(at) != 100*time.Millisecond {
			t.Fatal("capacity wait spent or accumulated permits", time.Since(at), err)
		}
		release()
	})
}
