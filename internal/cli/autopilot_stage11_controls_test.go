package cli

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"ffuuzz/internal/autopilot"
	"ffuuzz/internal/autopilot/contract"
)

// The model token cap is independent of the call cap. Its safe reservation
// must also fence the already prepared HTTP path, without rotating its claim.
func TestStage11LiveTokenReservationHaltsModelAndPreparedTargetTogether(t *testing.T) {
	f := newAttemptE2EFixture(t)
	view, err := f.service.Get(context.Background(), f.task)
	if err != nil {
		t.Fatal(err)
	}
	limits := view.Document.Task.Limits
	limits.Tokens = 31
	if _, err := f.service.ApproveConstraints(context.Background(), autopilot.ApproveConstraintsRequest{Command: f.base.command(t, "stage11-token-cap"), ConstraintsRef: view.Document.Task.ApprovedConstraintsRef, Limits: limits}); err != nil {
		t.Fatal(err)
	}
	request := autopilot.ModelRequest{TaskID: f.task, BackendID: "fixture", InputTokens: 10, OutputTokens: 20}
	first, err := f.service.AdmitModel(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Complete(autopilot.ModelUsage{InputTokens: 7, OutputTokens: 4, Attempted: true}); err != nil {
		t.Fatal(err)
	}
	// Eleven spent tokens plus thirty reserved tokens cannot fit in 31,
	// despite 39 model calls and the entire HTTP budget still being available.
	if lease, err := f.service.AdmitModel(context.Background(), request); !errors.Is(err, contract.ErrBudget) || lease != nil {
		t.Fatal("full output reservation bypassed the independent token cap", lease, err)
	}
	budget, err := f.store.GetBudget(context.Background(), f.task)
	if err != nil || !budget.Exhausted || budget.Outstanding != 0 || budget.Usage.ModelCalls != 1 || budget.Usage.InputTokens != 7 || budget.Usage.OutputTokens != 4 || budget.Usage.TargetAttempts != 0 {
		t.Fatal("token denial lost its exact settled accounting or left a reservation", budget, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if result, err := f.runWithoutSettlement(ctx, f.attempt.ClaimID); !errors.Is(err, contract.ErrBudget) || result.Verdict != "" || f.sends.Load() != 0 {
		t.Fatal("token halt left prepared target execution admitted", result, f.sends.Load(), err)
	}
	retained, err := f.service.GetReproductionAttempt(context.Background(), f.task, f.attempt.ID)
	if err != nil || !reflect.DeepEqual(retained, f.attempt) {
		t.Fatal("cross-kind budget halt rewrote the immutable claimed attempt", retained, err)
	}
	after, err := f.store.GetBudget(context.Background(), f.task)
	if err != nil || !reflect.DeepEqual(after, budget) {
		t.Fatal("denied physical work charged a new permit", after, budget, err)
	}
}

func TestStage11LiveTaskDeadlineExpiresInferenceQueueBeforeProviderOrTarget(t *testing.T) {
	f := newAttemptE2EFixture(t)
	view, err := f.service.Get(context.Background(), f.task)
	if err != nil {
		t.Fatal(err)
	}
	limits := view.Document.Task.Limits
	// Preserve the original Start. Leave between one and two seconds, even if
	// building this isolated SQL fixture took longer on a busy machine.
	limits.DurationSeconds = int64(time.Since(view.Document.Task.StartedAt)/time.Second) + 2
	if _, err := f.service.ApproveConstraints(context.Background(), autopilot.ApproveConstraintsRequest{Command: f.base.command(t, "stage11-task-deadline"), ConstraintsRef: view.Document.Task.ApprovedConstraintsRef, Limits: limits}); err != nil {
		t.Fatal(err)
	}
	request := autopilot.ModelRequest{TaskID: f.task, BackendID: "fixture", InputTokens: 1, OutputTokens: 1}
	first, err := f.service.AdmitModel(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	var completed bool
	t.Cleanup(func() {
		if !completed {
			if err := first.Complete(autopilot.ModelUsage{InputTokens: 1, OutputTokens: 1, Attempted: true}); err != nil {
				t.Error(err)
			}
		}
	})
	queued := make(chan error, 1)
	go func() {
		lease, err := f.service.AdmitModel(context.Background(), request)
		if lease != nil {
			if settleErr := lease.Complete(autopilot.ModelUsage{}); settleErr != nil {
				err = errors.Join(err, settleErr)
			}
			if err == nil {
				err = errors.New("queued inference acquired a provider permit")
			}
		}
		queued <- err
	}()
	select {
	case err := <-queued:
		t.Fatal("the process inference slot did not retain the queued call", err)
	case <-time.After(30 * time.Millisecond):
	}
	deadlineWait := time.NewTimer(3 * time.Second)
	defer deadlineWait.Stop()
	select {
	case err := <-queued:
		if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("task deadline did not cancel inference queueing", err)
		}
	case <-deadlineWait.C:
		t.Fatal("queue wait ignored the approved task deadline")
	}
	// Task cancellation callbacks run independently; observe both completions.
	select {
	case <-first.Context().Done():
	case <-deadlineWait.C:
		t.Fatal("task expiry did not also cancel the existing model lease")
	}
	if err := first.Complete(autopilot.ModelUsage{InputTokens: 1, OutputTokens: 1, Attempted: true}); err != nil {
		t.Fatal("expiry prevented prepaid factual settlement", err)
	}
	completed = true
	budget, err := f.store.GetBudget(context.Background(), f.task)
	if err != nil || budget.Outstanding != 0 || budget.Usage.ModelCalls != 1 || budget.Usage.InputTokens != 1 || budget.Usage.OutputTokens != 1 || budget.Usage.TargetAttempts != 0 {
		t.Fatal("the expired queue consumed another provider/target reservation", budget, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if result, err := f.runWithoutSettlement(ctx, f.attempt.ClaimID); err == nil || result.Verdict != "" || f.sends.Load() != 0 {
		t.Fatal("expired task admitted previously prepared target input", result, f.sends.Load(), err)
	}
	retained, err := f.service.GetReproductionAttempt(context.Background(), f.task, f.attempt.ID)
	if err != nil || !reflect.DeepEqual(retained, f.attempt) {
		t.Fatal("expiry invented an attempt result or replaced its owner", retained, err)
	}
}
