package autopilot

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"ffuuzz/internal/autopilot/contract"
	spark "github.com/v0lka/sp4rk/llm"
)

func TestPlannerReadLoopRetainsReadyChildAndRecordsSafeFailure(t *testing.T) {
	var f fixture
	var calls atomic.Int32
	f, planner, childCalls, _ := plannerRuntimeFixture(t, factoryCaller(func(_ context.Context, request spark.ChatRequest) (*spark.ChatResponse, error) {
		switch calls.Add(1) {
		case 1:
			return plannerResponse(t, "delegate_role", map[string]any{"plan_version": 1, "step_id": f.steps[0].ID}), nil
		case 2, 3:
			return plannerResponse(t, "get_step_result", map[string]string{"step_id": f.steps[0].ID}), nil
		case 4:
			if !nativePlannerPhaseContains(request, "NO_READ_PROGRESS") || !nativePlannerPhaseContains(request, "Selected immutable operation inspected") {
				t.Fatal("read-loop correction removed the actual completed child evidence")
			}
			return plannerResponse(t, "get_step_result", map[string]string{"step_id": f.steps[0].ID}), nil
		default:
			t.Fatal("read loop dispatched another inference")
			return nil, contract.ErrInvalid
		}
	}))
	if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("read-loop-plan"), Plan: strictPlannerPlan(f)}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Start(context.Background(), StartRequest{Command: f.cmd("read-loop-start"), PlanVersion: 1, ConstraintsRef: f.constraints}); err != nil {
		t.Fatal(err)
	}
	req := PlannerRequest{TaskID: f.id, Key: "read-loop"}
	observed, err := planner.Run(context.Background(), req)
	if err != nil || observed.Status != "failed" || observed.Failure == nil || observed.Failure.Code != "NO_READ_PROGRESS" || !validRoleFailure(observed.Failure) {
		t.Fatal("bounded read loop did not persist its distinct safe failure", observed, err)
	}
	view, err := f.service.Get(context.Background(), f.id)
	if err != nil || calls.Load() != 4 || childCalls.Load() != 2 || len(view.Document.Delegations) != 1 || view.Document.Task.PlanVersion != 1 || view.Document.Task.State != contract.Running || view.Document.ReportSeal != nil {
		t.Fatal("read guard repeated work or changed task completion/history", err, calls.Load(), childCalls.Load())
	}
	for _, child := range view.Document.Delegations {
		if child.Status != "completed" || child.Result == nil || child.Result.Outcome != "ready" || child.CleanupPending {
			t.Fatal("read guard rewrote the accepted child result")
		}
	}
	duplicate, err := planner.Run(context.Background(), req)
	if err != nil || duplicate.Status != "failed" || duplicate.Failure == nil || duplicate.Failure.Code != "NO_READ_PROGRESS" || calls.Load() != 4 || childCalls.Load() != 2 {
		t.Fatal("observing a failed read interaction repeated inference", duplicate, err)
	}
}

func TestReadProgressFailureDoesNotExposePrivateErrorText(t *testing.T) {
	failure := roleFailure(wrappedReadProgressError{}, "failed")
	if failure == nil || failure.Code != "NO_READ_PROGRESS" || !validRoleFailure(failure) || strings.Contains(failure.Message, "PRIVATE") || failure.Retryable {
		t.Fatal("read-loop failure was not a bounded public category", failure)
	}
}

type wrappedReadProgressError struct{}

func (wrappedReadProgressError) Error() string { return "PRIVATE_PROVIDER_ERROR_CANARY" }
func (wrappedReadProgressError) Unwrap() error { return contract.ErrReadNoProgress }
