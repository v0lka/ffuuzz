package artifactio

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
)

func TestRemoveEvidenceConfinedAndRetryable(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	campaign, finding, retained := uuid.NewString(), uuid.NewString(), uuid.NewString()
	dir := filepath.Join(root, campaign)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{finding + ".json", finding + ".json.tmp", retained + ".json"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("retained"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := RemoveEvidence(context.Background(), root, campaign, finding); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{finding + ".json", finding + ".json.tmp"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Fatal("deleted evidence remains", err)
		}
	}
	if data, err := os.ReadFile(filepath.Join(dir, retained+".json")); err != nil || string(data) != "retained" {
		t.Fatal("unselected evidence changed", err)
	}
	// A leaf symlink is removed itself; its outside target stays intact.
	private := filepath.Join(outside, "private")
	if err := os.WriteFile(private, []byte("outside"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(private, filepath.Join(dir, finding+".json")); err != nil {
		t.Fatal(err)
	}
	if err := RemoveEvidence(context.Background(), root, campaign, finding); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(private); err != nil || string(data) != "outside" {
		t.Fatal("escaped the artifact root", err)
	}
}

func TestRemoveEvidenceRejectsDirectoryLinksAndInvalidSelection(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	campaign, finding := uuid.NewString(), uuid.NewString()
	file := filepath.Join(outside, finding+".json")
	if err := os.WriteFile(file, []byte("outside"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, campaign)); err != nil {
		t.Fatal(err)
	}
	if err := RemoveEvidence(context.Background(), root, campaign, finding); err == nil {
		t.Fatal("directory symlink accepted")
	}
	if err := RemoveEvidence(context.Background(), root, "../"+campaign, finding); err == nil {
		t.Fatal("traversal accepted")
	}
	if _, err := os.Stat(file); err != nil {
		t.Fatal("outside evidence deleted", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := RemoveEvidence(ctx, root, campaign, finding); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := RemoveEvidence(context.Background(), filepath.Join(root, "missing"), uuid.NewString(), finding); err == nil {
		t.Fatal("missing root accepted as completed cleanup")
	}
	if err := RemoveEvidence(context.Background(), root, uuid.NewString(), finding); err != nil {
		t.Fatal("missing evidence directory did not permit retry", err)
	}
}
