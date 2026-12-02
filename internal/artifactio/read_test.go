package artifactio

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestReadRejectsEscapeAndOversizedFile(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	secret := filepath.Join(outside, "secret")
	if err := os.WriteFile(secret, []byte("private"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"../secret", secret, "link", "."} {
		if _, err := Read(context.Background(), root, path); err == nil {
			t.Fatal("unsafe read accepted", path)
		}
	}
	f, err := os.Create(filepath.Join(root, "large"))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(MaxBytes + 1); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	if _, err := Read(context.Background(), root, "large"); err == nil {
		t.Fatal("oversized artifact accepted")
	}
}
