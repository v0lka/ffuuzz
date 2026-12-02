package operations

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"ffuuzz/internal/artifactio"
	"ffuuzz/internal/model"
)

func TestCaptureFindingEvidencePinsSizeOnlyForUnambiguousExactIdentity(t *testing.T) {
	for _, scenario := range []string{"verified", "legacy_artifact_association", "legacy_finding_run", "legacy_payload_run", "duplicate_identity", "escaped_duplicate_identity", "identity_case_alias", "duplicate_nonidentity"} {
		t.Run(scenario, func(t *testing.T) {
			finding, payload := evidenceSourceFixture(t)
			receipt := model.Artifact{ID: finding.ArtifactID, FindingID: finding.ID, State: "READY", FilePath: "PRIVATE_DIRECTORY/proof.json"}
			switch scenario {
			case "legacy_artifact_association":
				finding.ArtifactID = ""
			case "legacy_finding_run":
				finding.RunID = ""
			case "legacy_payload_run":
				finding.RunID, payload.RunID = "", ""
			}
			data, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			switch scenario {
			case "duplicate_identity":
				data = append([]byte(`{"finding_id":"`+finding.ID+`",`), data[1:]...)
			case "escaped_duplicate_identity":
				data = append([]byte(`{"finding_\u0069d":"`+finding.ID+`",`), data[1:]...)
			case "identity_case_alias":
				data = append([]byte(`{"FINDING_ID":"`+finding.ID+`",`), data[1:]...)
			case "duplicate_nonidentity":
				data = append([]byte(`{"private_duplicate":1,"private_duplicate":2,`), data[1:]...)
			}
			receipt.SizeBytes, receipt.SHA256 = int64(len(data)), artifactio.Digest(data)
			dir := t.TempDir()
			if err := artifactio.Write(context.Background(), dir, receipt.FilePath, data); err != nil {
				t.Fatal(err)
			}
			findingReads, receiptReads := 0, 0
			service := NewEphemeral(Config{ArtifactDir: dir, Findings: evidenceSourceFindingStore{get: func(context.Context, string) (*model.Finding, error) {
				findingReads++
				return &finding, nil
			}}, Artifacts: reportArtifactStoreFunc(func(context.Context, string) (*model.Artifact, error) {
				receiptReads++
				return &receipt, nil
			})})
			t.Cleanup(func() { _ = service.Close(context.Background()) })
			source, err := service.CaptureFindingEvidence(context.Background(), finding.ID, 4<<20)
			if err != nil || source == nil || source.State != "ready" || findingReads != 1 || receiptReads != 1 {
				t.Fatal("read-only evidence or source reads changed", source, err, findingReads, receiptReads)
			}
			wantSize := int64(0)
			if scenario == "verified" {
				wantSize = int64(len(data))
			}
			if source.ArtifactSizeBytes != wantSize {
				t.Fatal("size pinned without exact strict identity", source.ArtifactSizeBytes, wantSize)
			}
			encoded, err := json.Marshal(source)
			if err != nil || strings.Contains(string(encoded), "PRIVATE") || strings.Contains(string(encoded), "artifact_size_bytes") {
				t.Fatal("private local metadata escaped", string(encoded), err)
			}
		})
	}
}

func TestCaptureFindingEvidenceKeepsReadIdentityDuringReceiptLookup(t *testing.T) {
	finding, payload := evidenceSourceFixture(t)
	originalArtifact, originalRun := finding.ArtifactID, finding.RunID
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	receipt := model.Artifact{ID: originalArtifact, FindingID: finding.ID, State: "READY", FilePath: "source/proof.json", SizeBytes: int64(len(data)), SHA256: artifactio.Digest(data)}
	dir := t.TempDir()
	if err := artifactio.Write(context.Background(), dir, receipt.FilePath, data); err != nil {
		t.Fatal(err)
	}
	service := NewEphemeral(Config{ArtifactDir: dir, Findings: evidenceSourceFindingStore{get: func(context.Context, string) (*model.Finding, error) {
		return &finding, nil
	}}, Artifacts: reportArtifactStoreFunc(func(context.Context, string) (*model.Artifact, error) {
		// A port's retained pointer may change during the second lookup. The
		// projection must retain the identity of its first completed read.
		finding.RunID, finding.ArtifactID = "", ""
		return &receipt, nil
	})})
	t.Cleanup(func() { _ = service.Close(context.Background()) })
	source, err := service.CaptureFindingEvidence(context.Background(), finding.ID, 4<<20)
	if err != nil || source.State != "ready" || source.ArtifactSizeBytes != int64(len(data)) || source.Finding.ArtifactID != originalArtifact || source.Finding.RunID != originalRun || source.ArtifactRunID != originalRun {
		t.Fatal("source identity changed between lookups", source, err)
	}
}
