package operations

import (
	"context"

	"ffuuzz/internal/model"
)

// Optional reads preserve the explicit missing-artifact state used by previews.
func (s *FindingService) findingArtifact(ctx context.Context, id string) (*model.Artifact, error) {
	if s.cfg.Artifacts == nil {
		return nil, nil
	}
	return s.cfg.Artifacts.GetByFindingID(ctx, id)
}

func (s *FindingService) FindingArtifact(ctx context.Context, id string) (*model.Artifact, error) {
	id, err := NormalizeID(id)
	if err != nil {
		return nil, err
	}
	if s.cfg.Artifacts == nil {
		return nil, Fail("UNAVAILABLE", "artifact storage unavailable", KindUnavailable)
	}
	artifact, err := s.findingArtifact(ctx, id)
	if err != nil {
		return nil, err
	}
	if artifact == nil {
		return nil, Fail("NOT_FOUND", "artifact not found for this finding", KindNotFound)
	}
	return artifact, nil
}

// FindingArtifactData retains the complete original bytes for local downloads.
// Model-facing Artifact separately parses, limits and redacts the same evidence.
func (s *FindingService) FindingArtifactData(ctx context.Context, id string) ([]byte, error) {
	artifact, err := s.FindingArtifact(ctx, id)
	if err != nil {
		return nil, storageError(err, "GET_FAILED")
	}
	return ReadPublishedArtifactData(ctx, s.cfg.ArtifactDir, *artifact)
}
