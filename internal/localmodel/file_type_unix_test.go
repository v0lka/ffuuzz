//go:build darwin || linux

package localmodel

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestCandidateFIFORejectedBeforeBlockingOpen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "model.gguf")
	if err := syscall.Mkfifo(path, 0600); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(Verify(context.Background(), path, Artifact{}, nil), ErrIntegrity) {
		t.Fatal("nonregular file accepted")
	}
}

func TestRuntimeAndMetadataFIFOsNeverHoldReadiness(t *testing.T) {
	for _, name := range []string{"model.json", "runtime-files.json", filepath.Join(RuntimeVersion, "unexpected-pipe")} {
		t.Run(name, func(t *testing.T) {
			m := fixtureManager(t)
			path := filepath.Join(m.root, name)
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			if err := syscall.Mkfifo(path, 0600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- m.Ready(ctx) }()
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("FIFO accepted")
				}
			case <-time.After(time.Second):
				cancel()
				fd, err := syscall.Open(path, syscall.O_WRONLY|syscall.O_NONBLOCK, 0600)
				if err == nil {
					_ = syscall.Close(fd)
				}
				t.Fatal("FIFO blocked readiness")
			}
			cancel()
			if err := m.Unload(); err != nil {
				t.Fatal("readiness gate retained after rejection", err)
			}
		})
	}
}

func TestRegistrationFIFODoesNotBlockConstruction(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "model.json")
	if err := syscall.Mkfifo(path, 0600); err != nil {
		t.Fatal(err)
	}
	done := make(chan *Manager, 1)
	go func() { done <- New(root) }()
	select {
	case m := <-done:
		defer func() { _ = m.Close(context.Background()) }()
		if m.Status().ModelAvailable {
			t.Fatal("FIFO registration accepted")
		}
	case <-time.After(time.Second):
		fd, err := syscall.Open(path, syscall.O_WRONLY|syscall.O_NONBLOCK, 0600)
		if err == nil {
			_ = syscall.Close(fd)
		}
		t.Fatal("FIFO blocked construction")
	}
}
