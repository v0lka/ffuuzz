package cli

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"ffuuzz/internal/autopilot"
	"ffuuzz/internal/autopilot/contract"
	"github.com/google/uuid"
)

func attemptE2EAssertUnspent(t *testing.T, f *attemptE2EFixture) {
	t.Helper()
	budget, err := f.store.GetBudget(context.Background(), f.task)
	if err != nil || budget.Usage.TargetAttempts != 0 || budget.Outstanding != 0 || budget.Exhausted || f.sends.Load() != 0 {
		t.Fatal("denied execution consumed admission or reached transport", budget, f.sends.Load(), err)
	}
}

func attemptE2EApprove(t *testing.T, f *attemptE2EFixture, key, policyRef string, targetLimit int64) {
	t.Helper()
	view, err := f.service.Get(context.Background(), f.task)
	if err != nil {
		t.Fatal(err)
	}
	limits := view.Document.Task.Limits
	limits.TargetAttempts = targetLimit
	if _, err := f.service.ApproveConstraints(context.Background(), autopilot.ApproveConstraintsRequest{Command: f.base.command(t, key), ConstraintsRef: policyRef, Limits: limits}); err != nil {
		t.Fatal("trusted approval failed", err)
	}
}

func TestPreparedAttemptE2EWrongClaimDoesNotConsumeExactClaim(t *testing.T) {
	f := newAttemptE2EFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, test := range []struct {
		claim string
		want  error
	}{
		{"", contract.ErrInvalid},
		{"not-a-claim", contract.ErrInvalid},
		{uuid.NewString(), contract.ErrPermission},
	} {
		result, err := f.runWithoutSettlement(ctx, test.claim)
		if !errors.Is(err, test.want) || result.Verdict != "" {
			t.Fatal("wrong claim acquired execution authority", result, err)
		}
		attemptE2EAssertUnspent(t, f)
	}
	retained, err := f.service.GetReproductionAttempt(ctx, f.task, f.attempt.ID)
	if err != nil || !reflect.DeepEqual(retained, f.attempt) {
		t.Fatal("wrong claim changed the durable attempt", retained, err)
	}
	result, err := f.runWithoutSettlement(ctx, f.attempt.ClaimID)
	if err != nil || result.Verdict != "confirmed" || result.CompletedRuns != 3 || f.sends.Load() != 9 {
		t.Fatal("denied claim consumed the later exact claim", result, f.sends.Load(), err)
	}
}

func TestPreparedAttemptE2ESpentClaimCannotRepeatRunningAttempt(t *testing.T) {
	f := newAttemptE2EFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if result, err := f.runWithoutSettlement(ctx, f.attempt.ClaimID); err != nil || result.CompletedRuns != 3 || f.sends.Load() != 9 {
		t.Fatal("first owned execution failed", result, f.sends.Load(), err)
	}
	retained, err := f.service.GetReproductionAttempt(ctx, f.task, f.attempt.ID)
	if err != nil || retained.State != contract.AttemptRunning || !reflect.DeepEqual(retained, f.attempt) {
		t.Fatal("execution settled or rewrote the durable attempt", retained, err)
	}
	before, err := f.store.GetBudget(ctx, f.task)
	if err != nil || before.Usage.TargetAttempts != 9 || before.Outstanding != 0 {
		t.Fatal("first owned execution has unsettled sends", before, err)
	}
	result, err := f.runWithoutSettlement(ctx, f.attempt.ClaimID)
	if !errors.Is(err, contract.ErrConflict) || result.Verdict != "" || f.sends.Load() != 9 {
		t.Fatal("spent claim repeated physical execution", result, f.sends.Load(), err)
	}
	after, err := f.store.GetBudget(ctx, f.task)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatal("spent claim charged a replacement send", before, after, err)
	}
}

func TestPreparedAttemptE2ESharedBudgetDenialPreservesCauseAndSettlement(t *testing.T) {
	f := newAttemptE2EFixture(t)
	view, err := f.service.Get(context.Background(), f.task)
	if err != nil {
		t.Fatal(err)
	}
	attemptE2EApprove(t, f, "e2e-target-limit", view.Document.Task.ApprovedConstraintsRef, 2)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	result, err := f.runWithoutSettlement(ctx, f.attempt.ClaimID)
	if !errors.Is(err, contract.ErrBudget) || result.Verdict != "" || f.sends.Load() != 2 {
		t.Fatal("third send bypassed the shared cap or lost its denial cause", result, f.sends.Load(), err)
	}
	budget, err := f.store.GetBudget(context.Background(), f.task)
	if err != nil || budget.Usage.TargetAttempts != 2 || budget.Outstanding != 0 || !budget.Exhausted {
		t.Fatal("budget denial lost conservative exact send accounting", budget, err)
	}
	retained, err := f.service.GetReproductionAttempt(context.Background(), f.task, f.attempt.ID)
	if err != nil || !reflect.DeepEqual(retained, f.attempt) {
		t.Fatal("budget denial invented a durable attempt result", retained, err)
	}
	if _, err := f.runWithoutSettlement(ctx, f.attempt.ClaimID); err == nil || f.sends.Load() != 2 {
		t.Fatal("budget exhaustion authorized another physical send", f.sends.Load(), err)
	}
	view, err = f.service.Get(context.Background(), f.task)
	if err != nil || view.Document.Task.Usage.TargetAttempts != 2 {
		t.Fatal("task projection disagrees with the shared target budget", view, err)
	}
}

func TestPreparedAttemptE2ECurrentPermissionNarrowingAndRevocationBeforeWire(t *testing.T) {
	for _, test := range []struct {
		name  string
		path  string
		tools []string
	}{
		{"narrowed_path", "/other", []string{"reproduce_finding"}},
		{"revoked_tool", "/", []string{}},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newAttemptE2EFixture(t)
			current := uuid.NewString()
			raw := rolePipelineJSON(t, map[string]any{"schema_version": 1, "targets": []any{map[string]any{"origin": "http://fixture.invalid", "allow_paths": []string{test.path}, "exclude_paths": []string{}, "methods": []string{"GET"}}}, "credentials": []any{}, "tools": map[string][]string{"triage": test.tools}, "redirects": "none"})
			if err := f.service.PutSnapshot(context.Background(), contract.Snapshot{ID: current, TaskID: f.task, Kind: "constraints", Content: raw, ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
				t.Fatal(err)
			}
			view, err := f.service.Get(context.Background(), f.task)
			if err != nil {
				t.Fatal(err)
			}
			attemptE2EApprove(t, f, "e2e-current-approval", current, view.Document.Task.Limits.TargetAttempts)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			result, err := f.runWithoutSettlement(ctx, f.attempt.ClaimID)
			if !errors.Is(err, contract.ErrPermission) || result.Verdict != "" {
				t.Fatal("prepared bytes bypassed current user authority", result, err)
			}
			attemptE2EAssertUnspent(t, f)
			retained, err := f.service.GetReproductionAttempt(ctx, f.task, f.attempt.ID)
			if err != nil || !reflect.DeepEqual(retained, f.attempt) {
				t.Fatal("permission rejection changed immutable attempt history", retained, err)
			}
		})
	}
}

func TestPreparedAttemptE2ERecoveredClaimCannotStartExecution(t *testing.T) {
	f := newAttemptE2EFixture(t)
	recovered, err := autopilot.New(f.store, func(context.Context) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := recovered.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	if err := recovered.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	result, err := f.runWithoutSettlement(ctx, f.attempt.ClaimID)
	if !errors.Is(err, contract.ErrPermission) || result.Verdict != "" {
		t.Fatal("old prepared input restarted a recovered claim", result, err)
	}
	attemptE2EAssertUnspent(t, f)
	retained, err := recovered.GetReproductionAttempt(ctx, f.task, f.attempt.ID)
	if err != nil || retained.State != contract.AttemptInterrupted || retained.Owner != f.attempt.Owner || retained.Source != f.attempt.Source || retained.Result.Verdict != "unknown" {
		t.Fatal("recovery changed identity or invented an execution result", retained, err)
	}
}
