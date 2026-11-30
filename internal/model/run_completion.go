package model

import (
	"context"
	"errors"
)

// Both protocol runtimes use the same vocabulary without sharing their replay loops.
type RunCompletionReason string

const (
	RunCompleted          RunCompletionReason = "COMPLETED"
	RunTestLimit          RunCompletionReason = "TEST_LIMIT"
	RunRequestLimit       RunCompletionReason = "REQUEST_LIMIT"
	RunDurationLimit      RunCompletionReason = "DURATION_LIMIT"
	RunUserStopped        RunCompletionReason = "USER_STOPPED"
	RunRuntimeShutdown    RunCompletionReason = "RUNTIME_SHUTDOWN"
	RunProcessInterrupted RunCompletionReason = "PROCESS_INTERRUPTED"
	RunCanceled           RunCompletionReason = "CANCELED"
	RunExecutionFailed    RunCompletionReason = "EXECUTION_FAILED"
	RunStartupFailed      RunCompletionReason = "STARTUP_FAILED"
	RunStorageLimit       RunCompletionReason = "STORAGE_LIMIT"
)

// Cancellation causes survive propagation through preparation and execution contexts.
var (
	ErrRunUserStopped     = errors.New("run stopped by user")
	ErrRunRuntimeShutdown = errors.New("run stopped by runtime shutdown")
)

func (r RunCompletionReason) Valid() bool {
	switch r {
	case RunCompleted, RunTestLimit, RunRequestLimit, RunDurationLimit, RunUserStopped,
		RunRuntimeShutdown, RunProcessInterrupted, RunCanceled, RunExecutionFailed,
		RunStartupFailed, RunStorageLimit:
		return true
	}
	return false
}

// An individual RPC timeout is an execution result, not a campaign deadline.
func RunInterruptionReason(ctx context.Context) RunCompletionReason {
	switch {
	case errors.Is(context.Cause(ctx), ErrRunUserStopped):
		return RunUserStopped
	case errors.Is(context.Cause(ctx), ErrRunRuntimeShutdown):
		return RunRuntimeShutdown
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return RunDurationLimit
	default:
		return RunCanceled
	}
}
