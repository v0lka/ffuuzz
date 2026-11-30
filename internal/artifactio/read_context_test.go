package artifactio

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Valid evidence remains readable through the shared filesystem boundary.
func TestReadValidFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.json")
	content := []byte(`{"key":"value"}`)
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatalf("write file: %v", err)
	}

	data, err := Read(context.Background(), dir, "test.json")
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if string(data) != string(content) {
		t.Errorf("got %q, want %q", data, content)
	}
}

// A cancelled caller must receive its context error before filesystem work.
func TestReadCancelledContext(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.json")
	if err := os.WriteFile(path, []byte("data"), 0o644); err != nil {
		t.Fatalf("write file: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := Read(ctx, dir, "test.json")
	if !errors.Is(err, context.Canceled) {
		t.Errorf("got err=%v, want context.Canceled", err)
	}
}

// An expired deadline follows the same contract as explicit cancellation.
func TestReadExpiredContext(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.json")
	if err := os.WriteFile(path, []byte("data"), 0o644); err != nil {
		t.Fatalf("write file: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 1*time.Nanosecond)
	defer cancel()
	<-ctx.Done()

	_, err := Read(ctx, dir, "test.json")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("got err=%v, want context.DeadlineExceeded", err)
	}
}

// Missing evidence is distinct from cancellation and other filesystem errors.
func TestReadMissingFile(t *testing.T) {
	_, err := Read(context.Background(), t.TempDir(), "missing.json")
	if !errors.Is(err, os.ErrNotExist) {
		t.Errorf("got err=%v, want os.ErrNotExist", err)
	}
}
