package cli

import (
	"context"
	"encoding/hex"
	"errors"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/operations"
)

type attemptArtifactJournal interface {
	GetReproductionAttempt(context.Context, string, string) (*contract.ReproductionAttempt, error)
}

type attemptArtifactReader interface {
	VerifyFindingArtifact(context.Context, operations.ArtifactVerificationRequest) (*operations.ArtifactVerification, error)
}

// This local observation capability accepts only journal identities. It retains
// neither input bytes nor verification state and authorizes no execution.
type attemptArtifactVerifier struct {
	journal   attemptArtifactJournal
	artifacts attemptArtifactReader
}

func newAttemptArtifactVerifier(journal attemptArtifactJournal, artifacts attemptArtifactReader) (*attemptArtifactVerifier, error) {
	if journal == nil || artifacts == nil {
		return nil, contract.ErrInvalid
	}
	return &attemptArtifactVerifier{journal: journal, artifacts: artifacts}, nil
}

// Verify observes the exact historical source, including after task Stop or
// attempt completion. Success describes this read only, not future availability
// or permission to run an attempt. Legacy sources are never filled from live data.
func (v *attemptArtifactVerifier) Verify(ctx context.Context, taskID, attemptID string) (*operations.ArtifactVerification, error) {
	expected, err := attemptArtifactExpectation(ctx, v.journal, taskID, attemptID)
	if err != nil {
		return nil, err
	}
	verified, err := v.artifacts.VerifyFindingArtifact(ctx, *expected)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, ctxErr
	}
	if err != nil {
		return nil, attemptArtifactReadError(err)
	}
	if verified == nil {
		return nil, contract.ErrExecutionInputsUnavailable
	}
	result := *verified
	if !attemptArtifactMetadataMatches(*expected, result) {
		return nil, contract.ErrExecutionInputsUnavailable
	}
	return &result, nil
}

// Observation and preparation derive expectations through the same exact
// historical owner/source checks. Neither fills legacy metadata from live data.
func attemptArtifactExpectation(ctx context.Context, journal attemptArtifactJournal, taskID, attemptID string) (*operations.ArtifactVerificationRequest, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !canonicalReconID(taskID) || !canonicalReconID(attemptID) {
		return nil, contract.ErrInvalid
	}
	record, err := journal.GetReproductionAttempt(ctx, taskID, attemptID)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err != nil {
		return nil, attemptArtifactJournalError(err)
	}
	if record == nil || record.ID != attemptID || record.Owner.TaskID != taskID {
		return nil, contract.ErrPermission
	}
	source := record.Source
	if source.ArtifactSizeBytes == 0 || source.ArtifactRunID == "" {
		return nil, contract.ErrExecutionInputsUnavailable
	}
	for _, id := range []string{source.FindingID, source.ArtifactID, source.CampaignID, source.ArtifactRunID} {
		if !canonicalReconID(id) {
			return nil, contract.ErrPermission
		}
	}
	if source.ArtifactSizeBytes < 1 || source.ArtifactSizeBytes > contract.MaxAttemptArtifactBytes || len(source.ArtifactSHA256) != 64 {
		return nil, contract.ErrPermission
	}
	digest, err := hex.DecodeString(source.ArtifactSHA256)
	if err != nil || hex.EncodeToString(digest) != source.ArtifactSHA256 {
		return nil, contract.ErrPermission
	}
	expected := operations.ArtifactVerificationRequest{
		FindingID: source.FindingID, ArtifactID: source.ArtifactID,
		CampaignID: source.CampaignID, ArtifactRunID: source.ArtifactRunID,
		SizeBytes: source.ArtifactSizeBytes, SHA256: source.ArtifactSHA256,
	}
	return &expected, nil
}

func attemptArtifactMetadataMatches(expected operations.ArtifactVerificationRequest, result operations.ArtifactVerification) bool {
	return result.SchemaVersion == 2 && result.FindingID == expected.FindingID && result.ArtifactID == expected.ArtifactID && result.CampaignID == expected.CampaignID && result.ArtifactRunID == expected.ArtifactRunID && result.SizeBytes == expected.SizeBytes && result.SHA256 == expected.SHA256
}

func attemptArtifactReadError(err error) error {
	for _, cancelled := range []error{context.Canceled, context.DeadlineExceeded} {
		if errors.Is(err, cancelled) {
			return cancelled
		}
	}
	return contract.ErrExecutionInputsUnavailable
}

// Preserve application categories without retaining private storage error text.
func attemptArtifactJournalError(err error) error {
	for _, known := range []error{
		context.Canceled, context.DeadlineExceeded, contract.ErrNotFound,
		contract.ErrInvalid, contract.ErrPermission, contract.ErrOwnership,
		contract.ErrClosed, contract.ErrConflict, contract.ErrRoleUnavailable,
	} {
		if errors.Is(err, known) {
			return known
		}
	}
	return contract.ErrRoleUnavailable
}
