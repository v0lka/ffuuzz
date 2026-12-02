package localmodel

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
)

type cancelHashContext struct {
	context.Context
	cancel context.CancelFunc
	checks atomic.Int32
}

func (c *cancelHashContext) Err() error {
	if c.checks.Add(1) == 10 {
		c.cancel()
	}
	return c.Context.Err()
}

func TestRuntimeHashChecksCancellationBetweenFileChunks(t *testing.T) {
	root := t.TempDir()
	f, err := os.Create(filepath.Join(root, "library"))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(1 << 20); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	parent, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctx := &cancelHashContext{Context: parent, cancel: cancel}
	if _, err := runtimeFiles(ctx, root); !errors.Is(err, context.Canceled) {
		t.Fatal("regular runtime hashing ignored cancellation", err)
	}
}

type cancelRead struct {
	cancel context.CancelFunc
	reads  int
}

func (r *cancelRead) Read(p []byte) (int, error) { r.reads++; p[0] = 'x'; r.cancel(); return 1, nil }

func TestIntegrityCopyCancelsBeforePublishingReadBytes(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	src := &cancelRead{cancel: cancel}
	var out bytes.Buffer
	if _, err := copyBounded(ctx, &out, src, 128); !errors.Is(err, context.Canceled) || src.reads != 1 || out.Len() != 0 {
		t.Fatal("cancelled copy continued", err, src.reads, out.Len())
	}
}

func TestIntegrityCopyRejectsGrowthPastLimit(t *testing.T) {
	var out bytes.Buffer
	if _, err := copyBounded(context.Background(), &out, bytes.NewBufferString("five!"), 4); !errors.Is(err, ErrIntegrity) || out.Len() > 4 {
		t.Fatal("unbounded file growth", err, out.Len())
	}
}

func TestIntegrityMetadataRejectsOversizeAndExtraDocuments(t *testing.T) {
	m := New(t.TempDir())
	defer func() { _ = m.Close(context.Background()) }()
	for _, c := range []struct {
		name string
		max  int64
	}{{"model.json", 8 << 10}, {"runtime-files.json", 128 << 10}} {
		t.Run(c.name, func(t *testing.T) {
			f, err := os.Create(filepath.Join(m.root, c.name))
			if err != nil {
				t.Fatal(err)
			}
			if err := f.Truncate(c.max + 1); err != nil {
				t.Fatal(err)
			}
			_ = f.Close()
			if c.name == "model.json" {
				_, err = m.readRegistration(context.Background())
			} else {
				err = m.verifyRuntime(context.Background())
			}
			if !errors.Is(err, ErrIntegrity) {
				t.Fatal("oversize metadata accepted", err)
			}
		})
	}
	if err := os.WriteFile(filepath.Join(m.root, "model.json"), []byte(`{"model_id":"`+ModelID+`","path":"/models/reviewed.gguf"} {}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.readRegistration(context.Background()); !errors.Is(err, ErrIntegrity) {
		t.Fatal("multiple metadata documents accepted", err)
	}
}

func TestRuntimeIntegrityKeepsContainedLibrarySymlinks(t *testing.T) {
	root := t.TempDir()
	content := []byte("reviewed library")
	if err := os.WriteFile(filepath.Join(root, "lib.1.dylib"), content, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("lib.1.dylib", filepath.Join(root, "lib.dylib")); err != nil {
		t.Fatal(err)
	}
	files, err := runtimeFiles(context.Background(), root)
	if err != nil || len(files) != 2 || files["lib.dylib"] != asset(content).SHA256 || files["lib.1.dylib"] != files["lib.dylib"] {
		t.Fatal("legitimate library link rejected", err, files)
	}
	outside := filepath.Join(t.TempDir(), "outside")
	_ = os.WriteFile(outside, content, 0600)
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Fatal(err)
	}
	if _, err := runtimeFiles(context.Background(), root); !errors.Is(err, ErrIntegrity) {
		t.Fatal("escaping runtime link accepted", err)
	}
}

func TestRuntimeIntegrityCancellationPreventsInstallFallback(t *testing.T) {
	m := fixtureManager(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := runtimeFiles(ctx, m.runtimeDir()); !errors.Is(err, context.Canceled) {
		t.Fatal("hash ignored cancellation", err)
	}
	if err := m.installRuntime(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled verification triggered fallback", err)
	}
	if _, err := os.Stat(filepath.Join(m.root, "llama-"+RuntimeVersion+".tar.gz.partial")); !os.IsNotExist(err) {
		t.Fatal("cancelled install started downloading")
	}
}

func TestFailedWorkerConstructionRemovesPreparationDirectory(t *testing.T) {
	m := fixtureManager(t)
	m.workerCommand = func() (*exec.Cmd, io.WriteCloser, error) { return nil, nil, errors.New("worker construction failed") }
	if err := m.Ready(context.Background()); !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
	paths, err := filepath.Glob(filepath.Join(m.root, ".process-*"))
	if err != nil || len(paths) != 0 {
		t.Fatal("private preparation directory leaked", paths, err)
	}
	if m.process != nil || m.Status().ErrorCode != "ENGINE_START_FAILED" {
		t.Fatal("failed preparation retained process or spinner")
	}
	if err := m.Unload(); err != nil {
		t.Fatal("preparation gate retained", err)
	}
}
