package autopilot

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/traffic"
)

// Stop retires admission without losing accounting for a previously accepted send.
func TestStopRetiresTrafficLaneWithActivePermits(t *testing.T) {
	f := foundation(t, true, 1)
	budget := &admissionStore{}
	f.service.budgets = budget
	limits := contract.DefaultLimits()
	limits.Concurrency = 1
	if _, err := f.service.ApproveConstraints(context.Background(), ApproveConstraintsRequest{Command: f.cmd("limit"), ConstraintsRef: f.constraints, Limits: limits}); err != nil {
		t.Fatal(err)
	}
	resource := ownedTraffic(t, f)
	ctx, err := f.service.BindTraffic(context.Background(), f.id, resource, nil)
	if err != nil {
		t.Fatal(err)
	}
	guard := traffic.HTTPGuardFromContext(ctx)
	release, err := guard.Lane.Enter(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	req, _ := http.NewRequest("GET", "http://fixture.test/api", nil)
	settled, err := guard.Admit(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	defer settled()
	waiting := make(chan error, 1)
	go func() {
		done, err := guard.Lane.Enter(context.Background())
		if done != nil {
			done()
		}
		waiting <- err
	}()
	if _, err = f.service.Stop(ctx, f.cmd("stop")); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-waiting:
		if !errors.Is(err, context.Canceled) {
			t.Fatal("waiter survived Stop", err)
		}
	case <-time.After(time.Second):
		t.Fatal("lane waiter did not wake")
	}
	f.service.mu.Lock()
	remaining := len(f.service.lanes)
	f.service.mu.Unlock()
	if remaining != 0 || guard.Context.Err() == nil {
		t.Fatal("stopped task retained admission", remaining)
	}
	release()
	release()
	settled()
	settled()
	if len(budget.settlements) != 1 {
		t.Fatal("accepted send lost or duplicated settlement", budget.settlements)
	}
	if _, err = f.service.BindTraffic(ctx, f.id, resource, nil); err == nil {
		t.Fatal("stopped task recreated its lane")
	}
}

// A new deadline cancels the old root but must not reset live traffic capacity.
func TestDeadlineChangeKeepsTrafficLaneAndActivePermits(t *testing.T) {
	f := foundation(t, true, 1)
	f.service.budgets = &admissionStore{}
	limits := contract.DefaultLimits()
	limits.Concurrency = 1
	if _, err := f.service.ApproveConstraints(context.Background(), ApproveConstraintsRequest{Command: f.cmd("limit"), ConstraintsRef: f.constraints, Limits: limits}); err != nil {
		t.Fatal(err)
	}
	resource := ownedTraffic(t, f)
	ctx, err := f.service.BindTraffic(context.Background(), f.id, resource, nil)
	if err != nil {
		t.Fatal(err)
	}
	old := traffic.HTTPGuardFromContext(ctx)
	release, err := old.Lane.Enter(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	limits.DurationSeconds++
	if _, err = f.service.ApproveConstraints(ctx, ApproveConstraintsRequest{Command: f.cmd("extend"), ConstraintsRef: f.constraints, Limits: limits}); err != nil {
		t.Fatal(err)
	}
	next, err := f.service.BindTraffic(ctx, f.id, resource, nil)
	if err != nil {
		t.Fatal(err)
	}
	current := traffic.HTTPGuardFromContext(next)
	if old.Context.Err() == nil || current.Context.Err() != nil || old.Lane != current.Lane {
		t.Fatal("deadline reset traffic ownership")
	}
	wait, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if done, err := current.Lane.Enter(wait); err == nil {
		done()
		t.Fatal("deadline reset active capacity")
	}
	release()
	done, err := current.Lane.Enter(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	done()
}

// Finalization and shutdown also release idle lanes, independently of Stop.
func TestTerminalLifecycleRetiresTrafficLanes(t *testing.T) {
	for _, shutdown := range []bool{false, true} {
		t.Run(map[bool]string{false: "finalize", true: "shutdown"}[shutdown], func(t *testing.T) {
			f := foundation(t, false, 0)
			lane := traffic.New(1, 1)
			f.service.lanes[f.id] = lane
			if shutdown {
				f.service.BeginShutdown()
			} else if _, err := f.service.Finalize(context.Background(), FinalizeRequest{Command: f.cmd("finish"), State: contract.Failed}); err != nil {
				t.Fatal(err)
			}
			if len(f.service.lanes) != 0 {
				t.Fatal("terminal lifecycle retained lanes")
			}
			if release, err := lane.Enter(context.Background()); err == nil {
				release()
				t.Fatal("retired controller still accepts work")
			}
		})
	}
}
