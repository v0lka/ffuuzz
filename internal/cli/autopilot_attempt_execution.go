package cli

import (
	"context"
	"errors"

	"ffuuzz/internal/autopilot"
	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
)

type preparedAttemptRunner interface {
	ReproducePrepared(context.Context, *operations.PreparedFindingArtifact, int) (model.ReproductionResult, error)
}

type preparedAttemptExecutor struct {
	owner  attemptArtifactJournal
	runner preparedAttemptRunner
}

func newPreparedAttemptExecutor(owner attemptArtifactJournal, runner preparedAttemptRunner) (*preparedAttemptExecutor, error) {
	if owner == nil || runner == nil {
		return nil, contract.ErrInvalid
	}
	return &preparedAttemptExecutor{owner: owner, runner: runner}, nil
}

// The host owns traffic and settlement. The runner owns only the sealed input.
func (e *preparedAttemptExecutor) runnerFor(input *preparedAttemptInput) autopilot.AttemptRunner {
	return func(ctx context.Context, runs int) (contract.AttemptResult, error) {
		result, err := e.runner.ReproducePrepared(ctx, input.artifact, runs)
		if err != nil {
			return contract.AttemptResult{}, preparedAttemptExecutionError(err)
		}
		return projectAttemptResult(result, runs)
	}
}

func (e *preparedAttemptExecutor) executionRecord(ctx context.Context, input *preparedAttemptInput, claimID string) (*contract.ReproductionAttempt, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if input == nil || input.artifact == nil || !canonicalReconID(claimID) || !canonicalReconID(input.metadata.TaskID) || !canonicalReconID(input.metadata.AttemptID) || input.artifact.Metadata() != input.metadata.Artifact {
		return nil, contract.ErrInvalid
	}
	metadata := input.metadata
	record, err := e.owner.GetReproductionAttempt(ctx, metadata.TaskID, metadata.AttemptID)
	if err != nil {
		return nil, attemptArtifactJournalError(err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if record == nil || record.ID != metadata.AttemptID || record.Owner.TaskID != metadata.TaskID || record.ClaimID != claimID {
		return nil, contract.ErrPermission
	}
	if record.State != contract.AttemptRunning {
		return nil, contract.ErrPermission
	}
	if record.CancelRequested {
		return nil, contract.ErrStopped
	}
	source, runs := record.Source, record.Runs
	expected := operations.ArtifactVerificationRequest{FindingID: source.FindingID, ArtifactID: source.ArtifactID, CampaignID: source.CampaignID, ArtifactRunID: source.ArtifactRunID, SizeBytes: source.ArtifactSizeBytes, SHA256: source.ArtifactSHA256}
	if !attemptArtifactMetadataMatches(expected, metadata.Artifact) {
		return nil, contract.ErrPermission
	}
	if runs < 3 || runs > 20 {
		return nil, contract.ErrInvalid
	}
	return record, nil
}

func preparedAttemptExecutionError(err error) error {
	for _, known := range []error{
		context.Canceled, context.DeadlineExceeded, contract.ErrBudget,
		contract.ErrStopped, contract.ErrPermission, contract.ErrOwnership,
		contract.ErrClosed, contract.ErrInterrupted, contract.ErrConflict,
		contract.ErrInvalid, contract.ErrLimit,
	} {
		if errors.Is(err, known) {
			return known
		}
	}
	return contract.ErrRoleUnavailable
}
