package artifactio

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestSyncRecoveredPreservesEvidenceAndRejectsUnsafePaths(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "a"), 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "a/finding.json")
	if err := os.WriteFile(path, []byte("evidence"), 0600); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := SyncRecovered(context.Background(), dir, "a/finding.json"); err != nil {
		t.Fatal(err)
	}
	if after, err := os.Stat(path); err != nil || !os.SameFile(before, after) {
		t.Fatal("file replaced", err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "evidence" {
		t.Fatal(err)
	}
	for _, name := range []string{"a/missing.json", "../escape.json", "a", "a/../a/finding.json"} {
		if err := SyncRecovered(context.Background(), dir, name); err == nil {
			t.Fatal("unsafe recovery", name)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := SyncRecovered(ctx, dir, "a/finding.json"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := os.Symlink("finding.json", filepath.Join(dir, "a/link.json")); err == nil {
		if err := SyncRecovered(context.Background(), dir, "a/link.json"); err == nil {
			t.Fatal("symbolic file accepted")
		}
	}
}
