package artifactio

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"ffuuzz/internal/model"
	"github.com/google/uuid"
)

func TestPublicationConcurrentBudgetAndTemporaryCleanup(t *testing.T) {
	dir := t.TempDir()
	budget, err := NewBudget(dir, 500, 100)
	if err != nil {
		t.Fatal(err)
	}
	var successes atomic.Int64
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := budget.Write(context.Background(), "campaign/"+uuid.NewString()+".json", make([]byte, 100))
			if err == nil {
				successes.Add(1)
			} else if !errors.Is(err, model.ErrStorageLimit) {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if successes.Load() != 5 {
		t.Fatalf("accepted %d files, budget permits five", successes.Load())
	}
	// Restart counts existing files; it must not reset the retained-data budget.
	restarted, err := NewBudget(dir, 500, 100)
	if err != nil {
		t.Fatal(err)
	}
	if err := restarted.Write(context.Background(), "campaign/new.json", []byte("x")); !errors.Is(err, model.ErrStorageLimit) {
		t.Fatal(err)
	}
	staging := filepath.Join(dir, "campaign", ".publish-"+uuid.NewString())
	if err := os.WriteFile(staging, []byte("unfinished secret"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := CleanupTemporary(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(staging); !os.IsNotExist(err) {
		t.Fatal("staging file remains")
	}
	files, err := os.ReadDir(filepath.Join(dir, "campaign"))
	if err != nil || len(files) != 5 {
		t.Fatal("cleanup changed completed evidence", err)
	}
}

func TestPublicationConfinesWritesAndVerifiesEvidence(t *testing.T) {
	dir := t.TempDir()
	outside := t.TempDir()
	sentinel := filepath.Join(outside, "evidence.json")
	if err := os.WriteFile(sentinel, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "escape")); err != nil {
		t.Skip(err)
	}
	if err := Write(context.Background(), dir, "escape/evidence.json", []byte("replace")); err == nil {
		t.Fatal("symlink write accepted")
	}
	if b, err := os.ReadFile(sentinel); err != nil || string(b) != "keep" {
		t.Fatal("external evidence changed")
	}
	for _, path := range []string{"../outside.json", "/absolute.json", "single.json"} {
		if err := Write(context.Background(), dir, path, []byte("x")); err == nil {
			t.Fatal(path)
		}
	}
	data := []byte(`{"evidence":"original"}`)
	if err := Write(context.Background(), dir, "campaign/finding.json", data); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadVerified(context.Background(), dir, "campaign/finding.json", int64(len(data)), Digest(data)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "campaign/finding.json"), []byte("modified"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadVerified(context.Background(), dir, "campaign/finding.json", int64(len(data)), Digest(data)); err == nil {
		t.Fatal("tampered evidence accepted")
	}
}
