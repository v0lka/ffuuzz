package cli

import (
	"context"
	"strings"
	"testing"

	"ffuuzz/internal/autopilot/contract"
)

func TestTriageProjectionLegacySnapshotSizeStaysUnknownWithoutRecapture(t *testing.T) {
	service, store, binding, findings, evidence, finding := triageProjectionFixture(t)
	source := evidence.sources[finding]
	wantNewSize := source.ArtifactSizeBytes
	source.ArtifactSizeBytes = 0
	ports, err := triageProjectionPorts(service, findings, evidence)
	if err != nil {
		t.Fatal(err)
	}
	before, err := ports.Evidence(context.Background(), binding, finding)
	if err != nil || before.State != "ready" || before.ArtifactSizeBytes != 0 {
		t.Fatal(before, err)
	}
	var retained contract.Snapshot
	for _, snapshot := range store.snapshots {
		if snapshot.Kind == "triage_evidence" {
			retained = snapshot
		}
	}
	if retained.ID == "" || strings.Contains(string(retained.Content), "artifact_size_bytes") {
		t.Fatal("legacy representation gained size", string(retained.Content))
	}
	retainedCount := len(store.snapshots)
	// A new capture could now establish a size. The old immutable identity is
	// nevertheless authoritative, including after the source is deleted.
	source.ArtifactSizeBytes = wantNewSize
	after, err := ports.Evidence(context.Background(), binding, finding)
	if err != nil || string(rolePipelineJSON(t, before)) != string(rolePipelineJSON(t, after)) {
		t.Fatal("legacy evidence was upgraded from mutable sources", after, err)
	}
	findings.refs, evidence.sources = nil, nil
	after, err = ports.Evidence(context.Background(), binding, finding)
	if err != nil || after.ArtifactSizeBytes != 0 || findings.calls.Load() != 1 || evidence.calls.Load() != 1 {
		t.Fatal("legacy snapshot recaptured sources", after, err, findings.calls.Load(), evidence.calls.Load())
	}
	stored := store.snapshots[retained.ID]
	if string(stored.Content) != string(retained.Content) || stored.SHA256 != retained.SHA256 || len(store.snapshots) != retainedCount {
		t.Fatal("legacy snapshot identity/content changed")
	}
}
