package operations

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"unicode/utf8"

	"ffuuzz/internal/model"
)

const maxArtifactVerificationBytes int64 = 4 << 20

// ArtifactVerificationRequest contains exact expected publication metadata.
// ArtifactRunID is the artifact's historical run, not a later occurrence run.
// No caller-supplied filesystem path is accepted.
type ArtifactVerificationRequest struct {
	FindingID     string `json:"finding_id"`
	ArtifactID    string `json:"artifact_id"`
	CampaignID    string `json:"campaign_id"`
	ArtifactRunID string `json:"artifact_run_id"`
	SizeBytes     int64  `json:"size_bytes"`
	SHA256        string `json:"sha256"`
}

// ArtifactVerification reports one completed read's integrity checks. It does
// not retain input bytes, authorize execution or guarantee future availability.
type ArtifactVerification struct {
	FindingID     string `json:"finding_id"`
	ArtifactID    string `json:"artifact_id"`
	CampaignID    string `json:"campaign_id"`
	ArtifactRunID string `json:"artifact_run_id"`
	SizeBytes     int64  `json:"size_bytes"`
	SHA256        string `json:"sha256"`
	SchemaVersion int    `json:"schema_version"`
}

// VerifyFindingArtifact is a read-only local integrity capability. It reads one
// finding, one receipt and its exact bounded file; it never selects a replacement
// on mismatch. Results contain no private finding fields, file paths or payload.
func (s *FindingService) VerifyFindingArtifact(ctx context.Context, expected ArtifactVerificationRequest) (*ArtifactVerification, error) {
	verified, err := s.readVerifiedFindingArtifact(ctx, expected)
	if err != nil {
		return nil, err
	}
	metadata := verified.metadata
	return &metadata, nil
}

type verifiedFindingArtifact struct {
	metadata    ArtifactVerification
	data        []byte
	findingType model.FindingType
}

// Both metadata observation and private input preparation consume this one
// bounded read. Preparation must never verify a file and then reopen it.
func (s *FindingService) readVerifiedFindingArtifact(ctx context.Context, expected ArtifactVerificationRequest) (*verifiedFindingArtifact, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	for _, id := range []string{expected.FindingID, expected.ArtifactID, expected.CampaignID, expected.ArtifactRunID} {
		if !evidenceSourceID(id) {
			return nil, invalidArtifactReference()
		}
	}
	if expected.SizeBytes < 1 || expected.SizeBytes > maxArtifactVerificationBytes || len(expected.SHA256) != 64 || !evidenceSourceDigest(expected.SHA256) {
		return nil, invalidArtifactReference()
	}
	if s.cfg.Findings == nil || s.cfg.Artifacts == nil {
		return nil, Fail("UNAVAILABLE", "artifact verification storage unavailable", KindUnavailable)
	}
	finding, err := s.cfg.Findings.GetByID(ctx, expected.FindingID)
	if err != nil {
		return nil, artifactVerificationStorageError(err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if finding == nil {
		return nil, Fail("NOT_FOUND", "finding not found", KindNotFound)
	}
	// Fix scalar identity/type before the separate publication receipt lookup.
	capturedFinding := *finding
	finding = &capturedFinding
	if finding.ID != expected.FindingID || finding.ArtifactID != expected.ArtifactID || finding.CampaignID != expected.CampaignID || finding.RunID != expected.ArtifactRunID {
		return nil, artifactVerificationMismatch()
	}
	artifact, err := s.cfg.Artifacts.GetByFindingID(ctx, expected.FindingID)
	if err != nil {
		return nil, artifactVerificationStorageError(err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if artifact == nil {
		return nil, artifactVerificationUnavailable()
	}
	receipt := *artifact
	if receipt.ID != expected.ArtifactID || receipt.FindingID != expected.FindingID || receipt.SizeBytes != expected.SizeBytes || receipt.SHA256 != expected.SHA256 {
		return nil, artifactVerificationMismatch()
	}
	if receipt.State != "READY" {
		return nil, artifactVerificationUnavailable()
	}
	data, err := readPublishedArtifactDataLimit(ctx, s.cfg.ArtifactDir, receipt, maxArtifactVerificationBytes)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return nil, context.Canceled
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, context.DeadlineExceeded
		}
		return nil, artifactVerificationUnavailable()
	}
	if !verifiedArtifactEnvelope(data, expected) {
		return nil, Fail("INVALID_ARTIFACT", "artifact identity envelope is invalid", KindUnprocessable)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	metadata := ArtifactVerification{FindingID: expected.FindingID, ArtifactID: expected.ArtifactID, CampaignID: expected.CampaignID, ArtifactRunID: expected.ArtifactRunID, SizeBytes: expected.SizeBytes, SHA256: expected.SHA256, SchemaVersion: 2}
	return &verifiedFindingArtifact{metadata: metadata, data: data, findingType: finding.Type}, nil
}

func invalidArtifactReference() error {
	return Fail("INVALID_ARTIFACT_REFERENCE", "canonical artifact identifiers, size and SHA-256 are required", KindInvalid)
}

func artifactVerificationMismatch() error {
	return Fail("ARTIFACT_MISMATCH", "artifact metadata differs from the expected source", KindUnprocessable)
}

func artifactVerificationUnavailable() error {
	return Fail("ARTIFACT_UNAVAILABLE", "artifact is unavailable or fails integrity checks", KindUnprocessable)
}

func artifactVerificationStorageError(err error) error {
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return context.DeadlineExceeded
	}
	return Fail("ARTIFACT_VERIFICATION_UNAVAILABLE", "artifact verification storage unavailable", KindUnavailable)
}

// Only the identity envelope is interpreted. Private nested payloads remain
// opaque; verification is not a check of their suitability for any execution.
// Duplicate top-level keys and case aliases cannot change identity semantics.
func verifiedArtifactEnvelope(data []byte, expected ArtifactVerificationRequest) bool {
	if !utf8.Valid(data) {
		return false
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return false
	}
	seen := map[string]bool{}
	for decoder.More() {
		token, err := decoder.Token()
		key, ok := token.(string)
		if err != nil || !ok || len(key) > 128 || seen[key] || len(seen) >= 64 {
			return false
		}
		seen[key] = true
		var value json.RawMessage
		if decoder.Decode(&value) != nil {
			return false
		}
		if key == "schema_version" {
			var version int
			if json.Unmarshal(value, &version) != nil || version != 2 {
				return false
			}
			continue
		}
		match := ""
		switch key {
		case "finding_id":
			match = expected.FindingID
		case "campaign_id":
			match = expected.CampaignID
		case "run_id":
			match = expected.ArtifactRunID
		default:
			for _, identity := range []string{"schema_version", "finding_id", "campaign_id", "run_id"} {
				if strings.EqualFold(key, identity) {
					return false
				}
			}
			continue
		}
		var id string
		if json.Unmarshal(value, &id) != nil || id != match {
			return false
		}
	}
	if token, err = decoder.Token(); err != nil || token != json.Delim('}') {
		return false
	}
	var trailing json.RawMessage
	if decoder.Decode(&trailing) != io.EOF {
		return false
	}
	return seen["schema_version"] && seen["finding_id"] && seen["campaign_id"] && seen["run_id"]
}
