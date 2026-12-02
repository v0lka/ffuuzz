package operations

import (
	"context"

	"ffuuzz/internal/model"
	"ffuuzz/internal/triage"
)

// FindingEvidence prepares inspectable data even when no analyzer is configured.
// It never starts a replay, changes a finding or calls a model.
func (s *FindingService) FindingEvidence(ctx context.Context, id string) (*model.FindingEvidence, error) {
	f, err := s.Finding(ctx, id)
	if err != nil {
		return nil, err
	}
	return s.findingEvidence(ctx, f)
}

func (s *FindingService) findingEvidence(ctx context.Context, f *model.Finding) (*model.FindingEvidence, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	a, err := s.findingArtifact(ctx, f.ID)
	if err != nil {
		return nil, err
	}
	if a == nil {
		return triage.BuildFindingEvidence(f, nil), nil
	}
	if a.FindingID != "" && a.FindingID != f.ID || f.ArtifactID != "" && a.ID != f.ArtifactID {
		return nil, Fail("INVALID_ARTIFACT", "artifact identity does not match the finding", KindUnprocessable)
	}
	data, err := ReadPublishedArtifactData(ctx, s.cfg.ArtifactDir, *a)
	if err != nil {
		return nil, err
	}
	raw, err := parseArtifactPayload(data)
	if err != nil {
		return nil, err
	}
	// Include the verified storage row's identity, including legacy findings that
	// do not yet carry artifact_id. Raw paths and digests stay local.
	copyFinding := *f
	if a.ID != "" {
		copyFinding.ArtifactID = a.ID
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return triage.BuildFindingEvidence(&copyFinding, raw), nil
}
