package autopilotadapter

import (
	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/model"
	"github.com/google/uuid"
	"strings"
	"testing"
)

func TestBoundedTriageEvidenceOmitsSavedModelTextWithoutMutatingSource(t *testing.T) {
	input := &model.FindingEvidence{SchemaVersion: 3, State: "ready", Samples: []model.EvidenceSample{}, Limitations: []string{}, MLScore: &model.MLScore{Model: "https://PRIVATE_MODEL_PATH"}}
	projection := boundedFindingEvidence(input)
	if strings.Contains(string(projection), "PRIVATE_MODEL_PATH") || input.MLScore.Model != "https://PRIVATE_MODEL_PATH" {
		t.Fatal("saved model text escaped or immutable projection source changed", string(projection))
	}
}

func TestTriageSafeFindingProjectsOnlyVerifiedBoundSizeAndMatchingReceipt(t *testing.T) {
	for _, scenario := range []string{"verified", "unknown", "negative", "oversized", "receipt_size", "receipt_id", "receipt_finding", "finding_artifact", "receipt_state", "receipt_digest", "artifact_run", "legacy_run"} {
		t.Run(scenario, func(t *testing.T) {
			_, evidence, finding := reportProjectionFixture(t)
			source := evidence.sources[finding]
			wantSize := source.ArtifactSizeBytes
			switch scenario {
			case "unknown":
				source.ArtifactSizeBytes = 0
			case "negative":
				source.ArtifactSizeBytes = -1
			case "oversized":
				source.ArtifactSizeBytes, source.Artifact.SizeBytes = contract.MaxAttemptArtifactBytes+1, contract.MaxAttemptArtifactBytes+1
			case "receipt_size":
				source.Artifact.SizeBytes++
			case "receipt_id":
				source.Artifact.ID = uuid.NewString()
			case "receipt_finding":
				source.Artifact.FindingID = uuid.NewString()
			case "finding_artifact":
				source.Finding.ArtifactID = ""
			case "receipt_state":
				source.Artifact.State = "PENDING"
			case "receipt_digest":
				source.Artifact.SHA256 = "PRIVATE_DIGEST"
			case "artifact_run":
				source.ArtifactRunID = uuid.NewString()
			case "legacy_run":
				source.Finding.RunID = ""
			}
			_, proof := ProjectFindingEvidence(source, []string{uuid.NewString()}, uuid.NewString())
			if scenario != "verified" {
				wantSize = 0
			}
			if proof.ArtifactSizeBytes != wantSize {
				t.Fatal("unverified size projected", proof.ArtifactSizeBytes, wantSize)
			}
			encoded := string(reportJSON(t, proof))
			if strings.Contains(encoded, "PRIVATE") || strings.Contains(encoded, "file_path") {
				t.Fatal("private source escaped", encoded)
			}
		})
	}
}
