package cli

import (
	"context"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/recon"
	"github.com/google/uuid"
)

func TestAutopilotWorkspaceImportRetryUsesOriginalPrivateCapture(t *testing.T) {
	service, store, reader, task, constraints := executionImportFixture(t)
	inventory := uuid.NewString()
	importInputs := autopilotInputImporter(service, reader)
	selected := []string{reader.value.Recordings[0].ID}
	expires := time.Now().Add(time.Hour)
	store.failInventory = true
	if _, err := importInputs(context.Background(), task, inventory, constraints, selected, expires); err == nil {
		t.Fatal("expected publication failure")
	}
	if reader.executionCalls != 1 {
		t.Fatal(reader.executionCalls)
	}
	// Mutate the live source after the private capture. A retry must recover
	// that capture, including metadata, without reading a second source version.
	reader.value.Exchanges[0].Path = "/changed"
	reader.recordings = nil
	store.failInventory = false
	ref, err := importInputs(context.Background(), task, inventory, constraints, selected, expires)
	if err != nil || ref != inventory || reader.executionCalls != 1 || reader.calls != 0 {
		t.Fatal(ref, reader.executionCalls, err)
	}
	snapshot, err := service.GetSnapshot(context.Background(), task, inventory)
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := recon.ParseManifest(snapshot.Content)
	if err != nil || manifest.ExecutionRef != uuid.NewSHA1(uuid.MustParse(inventory), []byte("execution")).String() || manifest.ExecutionSHA256 == "" {
		t.Fatal(manifest, err)
	}
	if _, err := importInputs(context.Background(), task, inventory, constraints, selected, expires); err != nil || reader.executionCalls != 1 {
		t.Fatal("saved inventory reread source", err)
	}
}
