package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/operations"
)

type attemptArtifactPreparationReader interface {
	PrepareFindingArtifact(context.Context, operations.ArtifactVerificationRequest) (*operations.PreparedFindingArtifact, error)
}

type attemptArtifactPreparer struct {
	journal   attemptArtifactJournal
	artifacts attemptArtifactPreparationReader
}

func newAttemptArtifactPreparer(journal attemptArtifactJournal, artifacts attemptArtifactPreparationReader) (*attemptArtifactPreparer, error) {
	if journal == nil || artifacts == nil {
		return nil, contract.ErrInvalid
	}
	return &attemptArtifactPreparer{journal: journal, artifacts: artifacts}, nil
}

type preparedAttemptInputMetadata struct {
	TaskID    string                          `json:"task_id"`
	AttemptID string                          `json:"attempt_id"`
	Artifact  operations.ArtifactVerification `json:"artifact"`
}

// Input ownership and private bytes are sealed together. Only safe copied
// metadata is observable; no caller can replace the artifact or its identity.
type preparedAttemptInput struct {
	metadata preparedAttemptInputMetadata
	artifact *operations.PreparedFindingArtifact
}

func (p preparedAttemptInput) Metadata() preparedAttemptInputMetadata { return p.metadata }

func (p preparedAttemptInput) MarshalJSON() ([]byte, error) { return json.Marshal(p.metadata) }

func (p preparedAttemptInput) Format(state fmt.State, _ rune) {
	_, _ = io.WriteString(state, "<prepared attempt input>")
}

// Prepare is a private local read, including for historical attempts after Stop.
// It does not call Verify and reopen a file: one preparation port owns the exact
// verified bytes. A result is neither persisted nor an authorization to execute.
func (p *attemptArtifactPreparer) Prepare(ctx context.Context, taskID, attemptID string) (*preparedAttemptInput, error) {
	expected, err := attemptArtifactExpectation(ctx, p.journal, taskID, attemptID)
	if err != nil {
		return nil, err
	}
	artifact, err := p.artifacts.PrepareFindingArtifact(ctx, *expected)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, ctxErr
	}
	if err != nil {
		return nil, attemptArtifactReadError(err)
	}
	if artifact == nil {
		return nil, contract.ErrExecutionInputsUnavailable
	}
	metadata := artifact.Metadata()
	if !attemptArtifactMetadataMatches(*expected, metadata) {
		return nil, contract.ErrExecutionInputsUnavailable
	}
	return &preparedAttemptInput{metadata: preparedAttemptInputMetadata{TaskID: taskID, AttemptID: attemptID, Artifact: metadata}, artifact: artifact}, nil
}
