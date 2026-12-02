package traffic

import (
	"context"
	"testing"
	"testing/synctest"
	"time"
)

func TestHTTPGuardCopiesOnlyTrustedMetadata(t *testing.T) {
	observer, cancel := context.WithCancel(context.Background())
	guard := &HTTPGuard{Context: context.Background(), Lane: New(1, 5)}
	source := WithHTTPGuard(observer, guard)
	detached := CopyHTTPGuard(context.Background(), source)
	cancel()
	if detached.Err() != nil || HTTPGuardFromContext(detached) != guard {
		t.Fatal("detached execution lost its guard or inherited observer cancellation")
	}
}

func TestTaskPacingSharesCampaignsWithoutBankingPermitsOrSlots(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		global, task := New(2, 10), New(1, 2)
		first, second := NewLimiter(100), NewLimiter(100)
		ctx := WithHTTPGuard(context.Background(), &HTTPGuard{Lane: task})
		held, err := global.Acquire(WithPacing(ctx, first, 0))
		if err != nil {
			t.Fatal(err)
		}
		admitted := make(chan time.Time, 1)
		go func() {
			release, err := global.Acquire(WithPacing(ctx, second, 0))
			if err == nil {
				release()
			}
			admitted <- time.Now()
		}()
		synctest.Wait()
		if global.active != 1 || task.active != 1 {
			t.Fatal("task waiter occupied capacity")
		}
		start := time.Now()
		release, err := global.Acquire(context.Background())
		if err != nil || time.Since(start) != 100*time.Millisecond {
			t.Fatal("task waiter blocked unrelated traffic", err)
		}
		release()
		time.Sleep(time.Second)
		held()
		at := <-admitted
		release, err = global.Acquire(WithPacing(ctx, first, 0))
		if err != nil || time.Since(at) != 500*time.Millisecond {
			t.Fatal("task permits banked across campaign queue", time.Since(at), err)
		}
		release()
		if global.active != 0 || task.active != 0 {
			t.Fatal("joint leases leaked")
		}
	})
}

func TestTaskLimitReductionWakesAndPreservesInflight(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		global, task := New(4, 100), New(2, 100)
		ctx := WithHTTPGuard(context.Background(), &HTTPGuard{Lane: task})
		one, err := global.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		two, err := global.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		task.SetLimits(1, 2)
		result := make(chan func(), 1)
		go func() { release, _ := global.Acquire(ctx); result <- release }()
		synctest.Wait()
		time.Sleep(time.Second)
		one()
		synctest.Wait()
		select {
		case <-result:
			t.Fatal("reduced task capacity admitted while occupied")
		default:
		}
		two()
		release := <-result
		if release == nil {
			t.Fatal("reduction lost waiter")
		}
		release()
	})
}

func TestTaskLimitsIgnoreStaleVersionsAndUnchangedUpdates(t *testing.T) {
	lane := New(2, 5)
	lane.SetLimitsVersion(10, 1, 2)
	ctx, marker := NewHTTPAdmission(WithHTTPGuard(context.Background(), &HTTPGuard{Lane: lane}))
	release, err := lane.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	lane.SetLimitsVersion(11, 1, 2)
	lane.SetLimitsVersion(9, 2, 5)
	if !marker.Valid() || lane.capacity != 1 || lane.limiter.Rate() != 2 {
		t.Fatal("unchanged/stale update revoked or widened lease")
	}
	lane.SetLimitsVersion(12, 1, 1)
	if marker.Valid() {
		t.Fatal("new limits did not invalidate outstanding admission")
	}
}
