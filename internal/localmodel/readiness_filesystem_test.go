package localmodel

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// Asset verification can succeed while the private cache cannot create launch
// files. A completed failure must stop presenting verification as active work.
func TestReadinessFilesystemFailurePublishesTerminalReason(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("a read-only directory requires an unprivileged account")
	}
	m := fixtureManager(t)
	m.workerCommand = func() (*exec.Cmd, io.WriteCloser, error) {
		t.Error("filesystem rejection reached worker construction")
		return nil, nil, errors.New("unexpected worker construction")
	}
	if err := os.Chmod(m.root, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(m.root, 0700); err != nil {
			t.Error(err)
		}
	})

	err := m.Ready(context.Background())
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("filesystem failure changed the availability sentinel: %v", err)
	}
	status := m.Status()
	if status.State != "error" || status.ErrorCode != "ENGINE_START_FAILED" {
		t.Fatalf("completed readiness failure retained a busy status: %+v", status)
	}
	var category interface{ ModelFailureCode() string }
	if !errors.As(err, &category) || category.ModelFailureCode() != status.ErrorCode || strings.Contains(err.Error(), m.root) {
		t.Fatalf("readiness error lost its safe category: %v", err)
	}
	if m.HasActiveWork() || m.process != nil || m.socket != "" {
		t.Fatal("failed filesystem preparation retained runtime ownership")
	}
	m.Cancel()
	if after := m.Status(); after.State != status.State || after.ErrorCode != status.ErrorCode {
		t.Fatal("cancelling completed work changed its terminal reason", after)
	}
	entries, err := os.ReadDir(m.root)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".process-") {
			t.Fatal("failed readiness retained a process work directory")
		}
	}
}
