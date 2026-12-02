package operations

import (
	"context"
	"encoding/hex"
	"errors"

	"github.com/google/uuid"

	"ffuuzz/internal/model"
	"ffuuzz/internal/triage"
)

// FindingEvidenceSource is a local read projection. Finding and Artifact retain
// private metadata for the composition adapter; only Evidence is model-safe.
// No payload bytes or paths need to be copied into a model-facing snapshot.
type FindingEvidenceSource struct {
	Finding  model.Finding   `json:"-"`
	Artifact *model.Artifact `json:"-"`
	// ArtifactSizeBytes is pinned only after strict identity verification of
	// the same bytes used for Evidence. Zero preserves older read projections.
	ArtifactSizeBytes int64                  `json:"-"`
	ArtifactRunID     string                 `json:"artifact_run_id,omitempty"`
	Evidence          *model.FindingEvidence `json:"evidence"`
	State             string                 `json:"state"`
}

// CaptureFindingEvidence reads one finding and one artifact receipt, then derives
// evidence from those exact verified bytes. Missing or unsupported evidence is a
// fixed factual state; storage and cancellation failures remain errors. This
// method never starts work or changes a finding.
func (s *FindingService) CaptureFindingEvidence(ctx context.Context, id string, maxBytes int64) (*FindingEvidenceSource, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if maxBytes < 1 || maxBytes > 4<<20 {
		return nil, Fail("INVALID_LIMIT", "evidence read limit must be between 1 byte and 4 MiB", KindInvalid)
	}
	f, err := s.Finding(ctx, id)
	if err != nil {
		return nil, err
	}
	// Keep scalar source identity fixed across the separate receipt lookup.
	finding := *f
	f = &finding
	canonical, _ := NormalizeID(id)
	if f.ID != canonical || !evidenceSourceID(f.CampaignID) || f.RunID != "" && !evidenceSourceID(f.RunID) {
		return nil, Fail("INVALID_SOURCE", "finding source identity is invalid", KindUnprocessable)
	}
	out := &FindingEvidenceSource{Finding: *f, Evidence: triage.BuildFindingEvidence(f, nil), State: "unavailable"}
	a, err := s.findingArtifact(ctx, f.ID)
	if err != nil {
		return nil, err
	}
	if a == nil {
		return out, nil
	}
	receipt := *a
	a = &receipt
	out.Artifact = &receipt
	unavailable := func(reason string) (*FindingEvidenceSource, error) {
		out.Evidence.Limitations = []string{reason}
		return out, nil
	}
	// New source snapshots require inspectable publication provenance. Legacy
	// rows remain readable through the existing public evidence capability.
	if !evidenceSourceID(a.ID) || a.FindingID != f.ID || f.ArtifactID != "" && f.ArtifactID != a.ID || a.State != "READY" || a.SizeBytes <= 0 || a.SizeBytes > maxBytes || !evidenceSourceDigest(a.SHA256) {
		return unavailable("artifact_publication_unverified")
	}
	data, err := readPublishedArtifactDataLimit(ctx, s.cfg.ArtifactDir, receipt, maxBytes)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, err
		}
		return unavailable("artifact_unavailable")
	}
	payload, err := parseArtifactPayload(data)
	if err != nil || payload.SchemaVersion != 2 || payload.FindingID != f.ID || payload.CampaignID != f.CampaignID || payload.RunID != "" && !evidenceSourceID(payload.RunID) || f.RunID != "" && payload.RunID != f.RunID {
		return unavailable("artifact_invalid")
	}
	copyFinding := *f
	copyFinding.ArtifactID = a.ID
	out.ArtifactRunID = payload.RunID
	// Keep legacy evidence behavior independent from strict metadata pinning:
	// missing associations or ambiguous envelopes remain readable without a
	// verified size. No finding, receipt or file is read a second time.
	expected := ArtifactVerificationRequest{FindingID: f.ID, ArtifactID: a.ID, CampaignID: f.CampaignID, ArtifactRunID: payload.RunID, SizeBytes: a.SizeBytes, SHA256: a.SHA256}
	if f.ArtifactID == a.ID && evidenceSourceID(f.RunID) && f.RunID == payload.RunID && verifiedArtifactEnvelope(data, expected) {
		out.ArtifactSizeBytes = a.SizeBytes
	}
	out.Evidence = triage.BuildFindingEvidence(&copyFinding, payload)
	out.State = out.Evidence.State
	return out, nil
}

func evidenceSourceID(value string) bool {
	id, err := uuid.Parse(value)
	return err == nil && id.String() == value
}

func evidenceSourceDigest(value string) bool {
	decoded, err := hex.DecodeString(value)
	return err == nil && len(decoded) == 32 && hex.EncodeToString(decoded) == value
}
