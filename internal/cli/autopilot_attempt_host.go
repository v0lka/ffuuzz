package cli

import (
	"context"

	"ffuuzz/internal/autopilot"
	"ffuuzz/internal/autopilot/contract"
)

// Only CLI captures operations' opaque input in a short-lived runner closure.
// No raw artifact, model result or execution capability enters role arguments.
func autopilotAttemptHost(service *autopilot.TaskService, preparer *attemptArtifactPreparer, executor *preparedAttemptExecutor) (*autopilot.AttemptHost, error) {
	if service == nil || preparer == nil || executor == nil {
		return nil, contract.ErrInvalid
	}
	return autopilot.NewAttemptHost(service, autopilot.AttemptPorts{CredentialRefs: func(ctx context.Context, record contract.ReproductionAttempt) ([]string, error) {
		return attemptCredentialRefs(ctx, service, record)
	}, Prepare: func(ctx context.Context, record contract.ReproductionAttempt) (autopilot.AttemptRunner, error) {
		input, err := preparer.Prepare(ctx, record.Owner.TaskID, record.ID)
		if err != nil {
			return nil, err
		}
		if _, err := executor.executionRecord(ctx, input, record.ClaimID); err != nil {
			return nil, err
		}
		return executor.runnerFor(input), nil
	}})
}
