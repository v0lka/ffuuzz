package artifactio

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// A forged small receipt cannot raise the allocation limit to MaxBytes.
func TestReadLimitRejectsActualFileBeforeReading(t *testing.T) {
	root := t.TempDir()
	p := filepath.Join(root, "evidence")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(1<<20 + 1); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	if data, err := ReadVerifiedLimit(context.Background(), root, "evidence", 1, Digest([]byte("x")), 1<<20); err == nil || data != nil {
		t.Fatal("forged size accepted", len(data), err)
	}
	if _, err := ReadLimit(context.Background(), root, "evidence", MaxBytes+1); err == nil {
		t.Fatal("unbounded read accepted")
	}
	// This file is below the caller limit but exceeds a forged size receipt.
	if err := os.WriteFile(p, make([]byte, 1<<20), 0600); err != nil {
		t.Fatal(err)
	}
	if data, err := ReadVerifiedLimit(context.Background(), root, "evidence", 1, Digest([]byte("x")), 1<<20); err == nil || data != nil {
		t.Fatal("small receipt bypassed read bound", len(data), err)
	}
	if data, err := ReadVerifiedLimit(context.Background(), root, "evidence", 0, "", 1<<20); err != nil || len(data) != 1<<20 {
		t.Fatal("legacy read changed", len(data), err)
	}
	if err := os.WriteFile(p, []byte("safe"), 0600); err != nil {
		t.Fatal(err)
	}
	data, err := ReadVerifiedLimit(context.Background(), root, "evidence", 4, Digest([]byte("safe")), 4)
	if err != nil || string(data) != "safe" {
		t.Fatal(string(data), err)
	}
}
