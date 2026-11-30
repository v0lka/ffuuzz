package db

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"github.com/google/uuid"
)

func claimedBudgetAttemptFixture(t *testing.T) (attemptDBFixture, contract.AttemptWrite, contract.ReproductionAttempt, contract.BudgetRequest) {
	t.Helper()
	f := newAttemptDBFixture(t, false)
	w := reserveAttemptDB(t, f)
	a := f.attempt
	a.State, a.ClaimID, a.StartedAt = contract.AttemptRunning, uuid.NewString(), time.Now().Round(time.Microsecond).UTC()
	claimed := attemptDBWrite(t, w.Write.Document, a, false, contract.AttemptReserved, "")
	if _, err := f.store.SaveAttempt(context.Background(), claimed); err != nil {
		t.Fatal(err)
	}
	in := contract.BudgetRequest{ID: uuid.NewString(), TaskID: a.Owner.TaskID, TaskRevision: claimed.Write.Document.Task.Revision, Epoch: a.Epoch, Kind: "target", PolicyRef: claimed.Write.Document.Task.ApprovedConstraintsRef, ClaimID: a.ClaimID}
	for id, resource := range claimed.Write.Document.Resources {
		if resource.Kind == "reproduction" && resource.ResourceID == a.ID {
			in.ResourceID = id
		}
	}
	return f, claimed, a, in
}

func TestLiveAutopilotReproductionBudgetClaimAndCancellation(t *testing.T) {
	f, claimed, a, in := claimedBudgetAttemptFixture(t)
	ctx := context.Background()
	wrong := in
	wrong.ClaimID = uuid.NewString()
	if _, err := f.store.ReserveBudget(ctx, wrong); !errors.Is(err, contract.ErrPermission) {
		t.Fatal("foreign claim admitted", err)
	}
	p, err := f.store.ReserveBudget(ctx, in)
	if err != nil || !p.Fresh {
		t.Fatal("exact claim refused", p, err)
	}
	a.CancelRequested = true
	cancelled := attemptDBWrite(t, claimed.Write.Document, a, false, contract.AttemptRunning, a.ClaimID)
	if _, err := f.store.SaveAttempt(ctx, cancelled); err != nil {
		t.Fatal(err)
	}
	duplicate, err := f.store.ReserveBudget(ctx, in)
	if err != nil || duplicate.Fresh || duplicate.ID != p.ID {
		t.Fatal("cancelled receipt retry granted a second effect/lost first receipt", duplicate, err)
	}
	wrong.ID = in.ID
	if _, err := f.store.ReserveBudget(ctx, wrong); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("changed claim reused first receipt", err)
	}
	in.ID, in.TaskRevision = uuid.NewString(), cancelled.Write.Document.Task.Revision
	if _, err := f.store.ReserveBudget(ctx, in); !errors.Is(err, contract.ErrStopped) {
		t.Fatal("cancelled attempt received another permit", err)
	}
	if _, err := f.store.SettleBudget(ctx, contract.BudgetSettlement{ID: p.ID, TaskID: p.TaskID, Epoch: p.Epoch, Attempted: true}); err != nil {
		t.Fatal("cancellation blocked factual settlement", err)
	}
	view, err := f.store.GetBudget(ctx, a.Owner.TaskID)
	if err != nil || view.Usage.TargetAttempts != 1 || view.Outstanding != 0 {
		t.Fatal("rejected sends consumed budget or cancellation refunded admitted effect", view, err)
	}
	assertBatchQuota(t, f.db)
}

func TestLiveAutopilotReproductionBudgetRequiresLedger(t *testing.T) {
	s, pool, w, resource := autopilotBudgetFixture(t, false)
	next := autopilotNextWrite(t, w.Document, "fake_reproduction_resource")
	r := next.Document.Resources[resource]
	r.Kind = "reproduction"
	next.Document.Resources[resource] = r
	if _, err := s.Save(context.Background(), next); err != nil {
		t.Fatal(err)
	}
	in := contract.BudgetRequest{ID: uuid.NewString(), TaskID: w.Document.Task.ID, TaskRevision: next.Document.Task.Revision, Epoch: w.Document.Task.Epoch, Kind: "target", PolicyRef: w.Document.Task.ApprovedConstraintsRef, ResourceID: resource, ClaimID: uuid.NewString()}
	if _, err := s.ReserveBudget(context.Background(), in); !errors.Is(err, contract.ErrPermission) {
		t.Fatal("resource without ledger authorized a permit", err)
	}
	view, err := s.GetBudget(context.Background(), in.TaskID)
	if err != nil || view.Usage.TargetAttempts != 0 {
		t.Fatal(view, err)
	}
	assertBatchQuota(t, &Database{DB: pool})
}

func TestLiveAutopilotRunAndReproductionShareLastPermit(t *testing.T) {
	f, claimed, _, reproduction := claimedBudgetAttemptFixture(t)
	ctx := context.Background()
	next := autopilotNextWrite(t, claimed.Write.Document, "shared_last_permit")
	next.Document.Task.Limits.TargetAttempts = 1
	step, delegation, action, resource := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	next.Document.Steps[step] = contract.Step{ID: step, Role: "fuzzer", Status: "completed"}
	next.Document.Delegations[delegation] = contract.Delegation{ID: delegation, StepID: step, Status: "completed"}
	next.Document.Actions[action] = contract.Action{ID: action, StepID: step, Kind: "campaign_start", Status: "completed"}
	next.Document.Resources[resource] = contract.Resource{ID: resource, ActionID: action, Kind: "run", ResourceID: uuid.NewString(), RunID: uuid.NewString(), Status: "active"}
	if _, err := f.store.Save(ctx, next); err != nil {
		t.Fatal(err)
	}
	reproduction.TaskRevision = next.Document.Task.Revision
	run := reproduction
	run.ID, run.ResourceID, run.ClaimID = uuid.NewString(), resource, ""
	var accepted atomic.Int64
	var wg sync.WaitGroup
	start := make(chan struct{})
	for _, request := range []contract.BudgetRequest{run, reproduction} {
		wg.Go(func() {
			<-start
			p, err := f.store.ReserveBudget(ctx, request)
			if err == nil && p.Fresh {
				accepted.Add(1)
			} else if !errors.Is(err, contract.ErrBudget) {
				t.Errorf("unexpected shared admission result: %+v %v", p, err)
			}
		})
	}
	close(start)
	wg.Wait()
	view, err := f.store.GetBudget(ctx, reproduction.TaskID)
	if err != nil || accepted.Load() != 1 || view.Usage.TargetAttempts != 1 {
		t.Fatal("run and reproduction did not share one atomic budget", accepted.Load(), view, err)
	}
	assertBatchQuota(t, f.db)
}

func TestLiveAutopilotReproductionBudgetStopBeforeQuotaAdmission(t *testing.T) {
	f, _, _, in := claimedBudgetAttemptFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	blocker, err := autopilotDataTx(ctx, f.db.DB)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = blocker.Rollback() }()
	result := make(chan error, 1)
	go func() { _, err := f.store.ReserveBudget(ctx, in); result <- err }()
	// Admission cannot pass the quota lock. Stop uses its independent control
	// row and must commit without waiting for that data transaction.
	if err := f.store.RequestStop(ctx, in.TaskID); err != nil {
		t.Fatal("Stop blocked by data admission", err)
	}
	if err := blocker.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-result; !errors.Is(err, contract.ErrStopped) {
		t.Fatal("queued admission crossed committed Stop", err)
	}
	view, err := f.store.GetBudget(ctx, in.TaskID)
	if err != nil || view.Usage.TargetAttempts != 0 {
		t.Fatal("stopped reservation consumed budget", view, err)
	}
	assertBatchQuota(t, f.db)
}

func TestLiveAutopilotReproductionBudgetQueuedAdmissionSeesCancellation(t *testing.T) {
	f, _, a, in := claimedBudgetAttemptFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	blocker, err := autopilotDataTx(ctx, f.db.DB)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = blocker.Rollback() }()
	if _, err := autopilotLockTask(ctx, blocker, in.TaskID); err != nil {
		t.Fatal(err)
	}
	// Hold the same task/quota locks used by SaveAttempt, and commit the
	// monotonic cancellation while a new budget reservation cannot advance.
	if _, err := blocker.ExecContext(ctx, `UPDATE autopilot_reproduction_attempts SET document=jsonb_set(document,'{cancel_requested}','true') WHERE task_id=$1 AND id=$2`, in.TaskID, a.ID); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() { _, err := f.store.ReserveBudget(ctx, in); result <- err }()
	if err := blocker.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-result; !errors.Is(err, contract.ErrStopped) {
		t.Fatal("queued admission missed committed attempt cancellation", err)
	}
	view, err := f.store.GetBudget(ctx, in.TaskID)
	if err != nil || view.Usage.TargetAttempts != 0 || view.Outstanding != 0 {
		t.Fatal("cancelled reservation consumed budget", view, err)
	}
	assertBatchQuota(t, f.db)
}
