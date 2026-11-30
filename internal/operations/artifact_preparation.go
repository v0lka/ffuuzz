package operations

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
)

// PreparedFindingArtifact owns the exact verified private bytes in memory.
// Its public surface exposes only metadata; no payload, mutable buffer or file
// path crosses this boundary. It has no authority to run or claim an attempt.
type PreparedFindingArtifact struct {
	metadata ArtifactVerification
	data     string
}

func (p PreparedFindingArtifact) Metadata() ArtifactVerification { return p.metadata }

func (p PreparedFindingArtifact) MarshalJSON() ([]byte, error) {
	return json.Marshal(p.metadata)
}

func (p PreparedFindingArtifact) String() string { return "<prepared finding artifact>" }

// Cover every formatting verb, including ones that otherwise recursively print
// private struct fields. Ordinary formatting must never reveal captured bytes.
func (p PreparedFindingArtifact) Format(state fmt.State, _ rune) {
	_, _ = io.WriteString(state, p.String())
}

// PrepareFindingArtifact validates and freezes one published artifact. It reads
// no source twice and performs no network, persistence, model or runner action.
// The returned object remains independent of later file/receipt edits; it is
// private to its caller and is never cached or added to a task journal here.
func (s *FindingService) PrepareFindingArtifact(ctx context.Context, expected ArtifactVerificationRequest) (*PreparedFindingArtifact, error) {
	verified, err := s.readVerifiedFindingArtifact(ctx, expected)
	if err != nil {
		return nil, err
	}
	if err := validatePreparedArtifact(ctx, verified.data, verified.metadata, verified.findingType); err != nil {
		return nil, err
	}
	input := &PreparedFindingArtifact{metadata: verified.metadata, data: string(verified.data)}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return input, nil
}
