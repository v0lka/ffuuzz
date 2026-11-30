package autopilot

import (
	"context"
	"errors"
	"time"

	"ffuuzz/internal/autopilot/contract"
)

// ExecuteAttemptRequest identifies an already claimed attempt. This trusted
// capability neither reserves work nor exposes an executor to a role.
type ExecuteAttemptRequest struct {
	TaskID, AttemptID, ClaimID string
	CredentialRefs             []string
}

// ExecuteReproductionAttempt owns one synchronous execution through its durable
// settlement. Once bound, observer cancellation cannot stop the accepted work.
// Known execution failures are returned as saved facts, not command errors.
func (s *TaskService) ExecuteReproductionAttempt(ctx context.Context, req ExecuteAttemptRequest, run func(context.Context, int) (contract.AttemptResult, error)) (*contract.ReproductionAttempt, error) {
	if run == nil || !validID(req.ClaimID) {
		return nil, public(contract.ErrInvalid)
	}
	record, err := s.GetReproductionAttempt(ctx, req.TaskID, req.AttemptID)
	if err != nil {
		return nil, err
	}
	if record.ClaimID != req.ClaimID || record.Epoch != s.epoch {
		return nil, public(contract.ErrOwnership)
	}
	// A retry observes the durable outcome; it never invokes the consumer again.
	if record.State.Terminal() {
		return record, nil
	}
	if record.Runs < 3 || record.Runs > 20 {
		return nil, public(contract.ErrInvalid)
	}
	bound, release, err := s.BindReproductionTraffic(ctx, req.TaskID, req.AttemptID, req.ClaimID, append([]string(nil), req.CredentialRefs...))
	if err != nil {
		return nil, err
	}
	defer release()
	// The binding is already counted in drain. Keep its private control lease
	// alive until the final write/observation, including after BeginShutdown.
	lease := &controlLease{service: s}
	lease.active.Store(true)
	defer lease.active.Store(false)
	result, runErr := runAttemptSafely(bound, record.Runs, run)
	if runErr == nil {
		runErr = bound.Err()
	}
	state := contract.AttemptCompleted
	if runErr == nil && !contract.ValidAttemptResult(state, record.Runs, result) {
		runErr = contract.ErrInvalid
	}
	if runErr != nil {
		state, result = failedAttemptExecution(record.Runs, runErr)
	} else {
		result = copyExecutedAttemptResult(result)
	}
	settle, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	settle = context.WithValue(settle, controlLeaseKey{}, lease)
	completed, err := s.settleExecutedAttempt(settle, req, state, result)
	if err != nil {
		// An uncertain write is not evidence of execution failure. Retain the
		// journal/claim and fence further local work; never retry target effects.
		s.retainAttemptSettlement(req, state, result)
		s.markTrafficUncertain(req.TaskID)
		return nil, public(contract.ErrInterrupted)
	}
	return completed, nil
}

func runAttemptSafely(ctx context.Context, runs int, run func(context.Context, int) (contract.AttemptResult, error)) (result contract.AttemptResult, err error) {
	defer func() {
		if recover() != nil {
			result, err = contract.AttemptResult{}, contract.ErrRoleUnavailable
		}
	}()
	return run(ctx, runs)
}

func failedAttemptExecution(runs int, err error) (contract.AttemptState, contract.AttemptResult) {
	state := contract.AttemptFailed
	result := contract.AttemptResult{Verdict: "unknown", CompletionReason: "failed", ErrorCode: "EXECUTION_FAILED", Runs: runs}
	switch {
	case errors.Is(err, contract.ErrExecutionInputsUnavailable):
		result.ErrorCode = "INPUTS_UNAVAILABLE"
	case errors.Is(err, contract.ErrBudget):
		result.ErrorCode = "BUDGET_EXHAUSTED"
	case errors.Is(err, contract.ErrPermission):
		result.ErrorCode = "PERMISSION_DENIED"
	case errors.Is(err, contract.ErrInvalid):
		result.ErrorCode = "INVALID_EXECUTION_RESULT"
	case errors.Is(err, context.DeadlineExceeded):
		result.ErrorCode = "DEADLINE_EXCEEDED"
	case errors.Is(err, context.Canceled), errors.Is(err, contract.ErrStopped):
		state, result.CompletionReason, result.ErrorCode = contract.AttemptCancelled, "cancelled", "CANCELLED"
	case errors.Is(err, contract.ErrInterrupted), errors.Is(err, contract.ErrClosed), errors.Is(err, contract.ErrOwnership):
		state, result.CompletionReason, result.ErrorCode = contract.AttemptInterrupted, "process_interrupted", "PROCESS_INTERRUPTED"
	}
	return state, result
}

func copyExecutedAttemptResult(result contract.AttemptResult) contract.AttemptResult {
	if result.Samples != nil {
		result.Samples = append([]contract.AttemptSample{}, result.Samples...)
	}
	for i := range result.Samples {
		if matched := result.Samples[i].Matched; matched != nil {
			value := *matched
			result.Samples[i].Matched = &value
		}
	}
	return result
}

func (s *TaskService) settleExecutedAttempt(ctx context.Context, req ExecuteAttemptRequest, state contract.AttemptState, result contract.AttemptResult) (*contract.ReproductionAttempt, error) {
	// This identity and payload remain identical across CAS/lost-ack retries.
	key := "execution-result/" + req.AttemptID + "/" + req.ClaimID
	var last error
	for retry := 0; retry < 5 && ctx.Err() == nil; retry++ {
		view, err := s.Get(ctx, req.TaskID)
		if err == nil {
			var completed *contract.ReproductionAttempt
			completed, err = s.CompleteReproductionAttempt(ctx, CompleteAttemptRequest{
				AttemptRequest: AttemptRequest{Command: Command{TaskID: req.TaskID, Key: key, ExpectedRevision: view.Document.Task.Revision}, AttemptID: req.AttemptID},
				ClaimID:        req.ClaimID, State: state, Result: result,
			})
			if err == nil {
				return completed, nil
			}
		}
		last = err
		if errors.Is(err, contract.ErrOwnership) || errors.Is(err, contract.ErrPermission) || errors.Is(err, contract.ErrInvalid) || errors.Is(err, contract.ErrNotFound) {
			break
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return nil, last
}
