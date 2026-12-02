package autopilot

import (
	"context"
	"errors"

	"ffuuzz/internal/autopilot/contract"
)

func (f *RoleFactory) finishRole(lease *controlLease, binding RoleBinding, claim string, runErr error, result *contract.RoleResult) error {
	ctx, cancel := context.WithTimeout(context.Background(), f.options.CleanupTimeout)
	defer cancel()
	ctx = context.WithValue(ctx, controlLeaseKey{}, lease)
	status := "failed"
	if result != nil {
		status = map[string]string{"ready": "completed", "partial": "partial", "needs_input": "needs_input"}[result.Outcome]
	}
	v, err := f.service.Get(ctx, binding.TaskID)
	if err != nil {
		return err
	}
	d := v.Document.Delegations[binding.DelegationID]
	if d.Status != "running" {
		return nil
	}
	if v.StopRequested || errors.Is(runErr, context.Canceled) || errors.Is(runErr, contract.ErrStopped) || errors.Is(runErr, contract.ErrClosed) {
		status = "cancelled"
		result = nil
	}
	if errors.Is(runErr, contract.ErrOwnership) || errors.Is(runErr, contract.ErrInterrupted) || errors.Is(runErr, context.DeadlineExceeded) {
		status = "interrupted"
		result = nil
	}
	if status == "completed" && stepHasWork(&v.Document, binding.StepID) && !f.service.fuzzerStartedReady(&v.Document, binding.StepID, result) {
		runErr = contract.ErrRoleResult
		status = "failed"
		result = nil
	}
	if status != "completed" {
		// A panic in cleanup cannot prevent the factual failure commit.
		cleanupCtx, cleanupCancel := context.WithTimeout(ctx, f.options.CleanupTimeout/2)
		cleanupErr := func() (err error) {
			defer func() {
				if recover() != nil {
					err = contract.ErrRoleUnavailable
				}
			}()
			return f.ports.Cleanup(cleanupCtx, cloneRoleBinding(binding))
		}()
		cleanupCancel()
		if cleanupErr != nil && runErr == nil && result == nil {
			runErr = cleanupErr
		}
	}
	var failure *contract.RoleFailure
	if result == nil {
		failure = roleFailure(runErr, status)
	}
	for attempt := 0; attempt < 8; attempt++ {
		v, err = f.service.Get(ctx, binding.TaskID)
		if err != nil {
			return err
		}
		d = v.Document.Delegations[binding.DelegationID]
		if d.Status != "running" {
			return nil
		}
		_, err = f.service.CompleteDelegation(ctx, CompleteDelegationRequest{Command: Command{TaskID: binding.TaskID, Key: "role-complete:" + claim, ExpectedRevision: v.Document.Task.Revision}, DelegationID: binding.DelegationID, Status: status, Result: result, DispatchID: claim, Failure: failure})
		if err == nil {
			return nil
		}
		if !errors.Is(err, contract.ErrConflict) {
			return err
		}
	}
	return public(contract.ErrConflict)
}

func roleFailure(err error, status string) *contract.RoleFailure {
	code, message := "OPERATION_FAILED", "Role execution failed"
	switch {
	case status == "cancelled" || status == "interrupted" || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded):
		code, message = "INTERRUPTED", "Role execution was interrupted"
	case errors.Is(err, contract.ErrBudget):
		code, message = "BUDGET_EXHAUSTED", "Task budget was exhausted"
	case errors.Is(err, contract.ErrNoProgress):
		code, message = "NO_PLAN_PROGRESS", "Planner repeated rejected plan proposals without progress"
	case errors.Is(err, contract.ErrReadNoProgress):
		code, message = "NO_READ_PROGRESS", "Planner repeated an unchanged completed step observation without progress"
	case safeModelFailure(err) != nil:
		return safeModelFailure(err)
	case errors.Is(err, contract.ErrExecutionInputsUnavailable):
		code, message = "INPUTS_UNAVAILABLE", "Selected execution inputs are unavailable"
	case errors.Is(err, contract.ErrRoleResult) || errors.Is(err, contract.ErrInvalid):
		code, message = "INVALID_ROLE_RESULT", "Role result did not pass validation"
	case errors.Is(err, contract.ErrPermission):
		code, message = "PERMISSION_DENIED", "Role permission was denied"
	case errors.Is(err, contract.ErrRoleUnavailable):
		code, message = "BACKEND_UNAVAILABLE", "Role capabilities are unavailable"
	}
	return &contract.RoleFailure{Code: code, Message: message}
}
