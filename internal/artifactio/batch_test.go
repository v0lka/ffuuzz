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
)

func TestBatchPublicationRequiresEveryDirectoryCommit(t *testing.T) {
	for _, fail := range []string{"", "a", "."} {
		t.Run("sync-"+fail, func(t *testing.T) {
			dir := t.TempDir()
			budget, err := NewBudget(dir, 100, 4)
			if err != nil {
				t.Fatal(err)
			}
			fault := errors.New("directory sync failed")
			calls := map[string]int{}
			budget.syncDirectory = func(root *os.Root, name string) error {
				calls[name]++
				// Every staged file is already renamed before a shared commit.
				for _, path := range []string{"a/1.json", "a/2.json", "b/3.json"} {
					if _, err := root.Stat(path); err != nil {
						t.Error("directory committed before files", path, err)
					}
				}
				if name == fail {
					return fault
				}
				return syncPublicationDirectory(root, name)
			}
			items := []Publication{{context.Background(), "a/1.json", []byte("one")}, {context.Background(), "a/2.json", []byte("two")}, {context.Background(), "b/3.json", []byte("three")}}
			results := budget.WriteBatch(items)
			for i, item := range items {
				wantFailure := fail == "." || (fail == "a" && i < 2)
				if errors.Is(results[i], fault) != wantFailure || (!wantFailure && results[i] != nil) {
					t.Fatal(i, results)
				}
				if _, err := ReadVerified(context.Background(), dir, item.Path, int64(len(item.Data)), Digest(item.Data)); err != nil {
					t.Fatal(err)
				}
			}
			if calls["a"] != 1 || calls["b"] != 1 || calls["."] != 1 || budget.files != 3 || budget.bytes != 11 {
				t.Fatal("commit/accounting mismatch", calls, budget.files, budget.bytes)
			}
			restarted, err := NewBudget(dir, 11, 4)
			if err != nil {
				t.Fatal(err)
			}
			if err := restarted.Write(context.Background(), "a/4.json", []byte("x")); !errors.Is(err, model.ErrStorageLimit) {
				t.Fatal("renamed files lost from budget after sync error", err)
			}
		})
	}
}

func TestBatchPublicationQuotasAndPerItemCancellation(t *testing.T) {
	dir := t.TempDir()
	budget, err := NewBudget(dir, 9, 3)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	items := []Publication{{ctx, "a/cancelled.json", []byte("x")}, {context.Background(), "a/1.json", []byte("1234")}, {context.Background(), "a/2.json", []byte("5678")}, {context.Background(), "a/full.json", []byte("abcd")}, {context.Background(), "a/3.json", []byte("9")}}
	results := budget.WriteBatch(items)
	if !errors.Is(results[0], context.Canceled) || !errors.Is(results[3], model.ErrStorageLimit) || results[1] != nil || results[2] != nil || results[4] != nil || budget.bytes != 9 || budget.files != 3 {
		t.Fatal(results, budget.bytes, budget.files)
	}
	if err := budget.Write(context.Background(), "a/1.json", []byte("new")); !errors.Is(err, model.ErrStorageLimit) {
		t.Fatal("replacement staging bypassed capacity", err)
	}
	if data, err := os.ReadFile(filepath.Join(dir, "a/1.json")); err != nil || string(data) != "1234" {
		t.Fatal("failed rewrite changed prior evidence", err)
	}
	if files, err := os.ReadDir(filepath.Join(dir, "a")); err != nil || len(files) != 3 {
		t.Fatal("staging or rejected file retained", files, err)
	}
}

func TestBatchPublicationRejectsRepeatedDestinationsAndLargeGroups(t *testing.T) {
	dir := t.TempDir()
	budget, err := NewBudget(dir, 100, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, items := range [][]Publication{
		{{context.Background(), "a/one.json", []byte("first")}, {context.Background(), "a/one.json", []byte("second")}},
		make([]Publication, MaxBatchFiles+1),
	} {
		for _, err := range budget.WriteBatch(items) {
			if err == nil {
				t.Fatal("invalid group accepted")
			}
		}
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
		t.Fatal("invalid group changed evidence", files, err)
	}
}

func TestBatchPublicationConfinesMixedInputs(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "escape")); err != nil {
		t.Skip(err)
	}
	_, err := NewBudget(dir, 1<<30, 10)
	// NewBudget refuses symlinks in existing storage. Add one after the scan to
	// exercise confined writes rather than relying only on startup validation.
	if err == nil {
		t.Fatal("startup accepted symlink")
	}
	if err := os.Remove(filepath.Join(dir, "escape")); err != nil {
		t.Fatal(err)
	}
	budget, err := NewBudget(dir, 1<<30, 10)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "escape")); err != nil {
		t.Fatal(err)
	}
	items := []Publication{{context.Background(), "escape/secret.json", []byte("bad")}, {context.Background(), "../outside.json", []byte("bad")}, {nil, "a/nil.json", nil}, {context.Background(), "a/large.json", make([]byte, MaxBytes+1)}, {context.Background(), "a/good.json", []byte("valid")}}
	results := budget.WriteBatch(items)
	for i, err := range results {
		if (err == nil) != (i == 4) {
			t.Fatal(i, results)
		}
	}
	if files, err := os.ReadDir(outside); err != nil || len(files) != 0 {
		t.Fatal("escaped root", files, err)
	}
}

func TestBatchPublicationCancellationDuringCommit(t *testing.T) {
	budget, err := NewBudget(t.TempDir(), 100, 10)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	budget.syncDirectory = func(root *os.Root, name string) error {
		cancel()
		return syncPublicationDirectory(root, name)
	}
	results := budget.WriteBatch([]Publication{{ctx, "a/finding.json", []byte("retained")}})
	if !errors.Is(results[0], context.Canceled) || budget.files != 1 || budget.bytes != 8 {
		t.Fatal("cancelled commit marked successful or escaped accounting", results, budget.files, budget.bytes)
	}
}

func TestBatchPublicationSharesBudgetWithSingleWrites(t *testing.T) {
	budget, err := NewBudget(t.TempDir(), 7, 7)
	if err != nil {
		t.Fatal(err)
	}
	var accepted atomic.Int64
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			base := string(rune('a' + i))
			items := []Publication{{context.Background(), base + "/1.json", []byte("x")}, {context.Background(), base + "/2.json", []byte("x")}}
			var results []error
			if i%2 == 0 {
				results = budget.WriteBatch(items)
			} else {
				results = []error{budget.Write(items[0].Context, items[0].Path, items[0].Data)}
			}
			for _, err := range results {
				if err == nil {
					accepted.Add(1)
				} else if !errors.Is(err, model.ErrStorageLimit) {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	if accepted.Load() != 7 || budget.files != 7 || budget.bytes != 7 {
		t.Fatal(accepted.Load(), budget.files, budget.bytes)
	}
}
