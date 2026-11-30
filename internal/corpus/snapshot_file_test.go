//go:build !windows

package corpus

import (
	"context"
	"os"
	"testing"
)

func TestSnapshotHasNoNamedSecretFile(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	s := testSnapshot(t, 4096, snapshotSession("private", 100))
	file := s.file.(*os.File)
	if _, err := os.Stat(file.Name()); !os.IsNotExist(err) {
		t.Fatal("snapshot still has a filesystem name", err)
	}
	if info, err := file.Stat(); err != nil || info.Mode().Perm() != 0600 {
		t.Fatal(info, err)
	}
	got, release, err := s.Borrow(context.Background(), 0)
	if err != nil || got.ID != "private" {
		t.Fatal(err)
	}
	release()
	if entries, err := os.ReadDir(os.Getenv("TMPDIR")); err != nil || len(entries) != 0 {
		t.Fatal("left named files", entries, err)
	}
}
