//go:build unix

package artifactio

import (
	"context"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestReadRejectsFIFOWithoutHanging(t *testing.T) {
	root := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(root, "pipe"), 0600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := Read(context.Background(), root, "pipe"); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("FIFO accepted")
		}
	case <-time.After(time.Second):
		t.Fatal("reader blocked")
	}
}
