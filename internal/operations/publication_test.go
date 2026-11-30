package operations

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"ffuuzz/internal/artifactio"
	"ffuuzz/internal/model"
)

func TestPublishedArtifactReadRejectsIncompleteAndChangedEvidence(t *testing.T) {
	dir := t.TempDir()
	body := []byte(`{"finding_id":"fixture"}`)
	if err := artifactio.Write(context.Background(), dir, "campaign/finding.json", body); err != nil {
		t.Fatal(err)
	}
	a := model.Artifact{FilePath: "campaign/finding.json", SizeBytes: int64(len(body)), SHA256: artifactio.Digest(body)}
	for _, state := range []string{"PENDING", "FAILED"} {
		a.State = state
		if b, err := ReadPublishedArtifactData(context.Background(), dir, a); b != nil || PublicError(err).Code != "ARTIFACT_UNAVAILABLE" {
			t.Fatal("incomplete evidence returned", err)
		}
	}
	a.State = "READY"
	if b, err := ReadPublishedArtifactData(context.Background(), dir, a); err != nil || string(b) != string(body) {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, a.FilePath), []byte(`{"finding_id":"changed"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if b, err := ReadPublishedArtifactData(context.Background(), dir, a); b != nil || PublicError(err).Code != "ARTIFACT_UNAVAILABLE" {
		t.Fatal("tampered evidence returned", err)
	}
}
