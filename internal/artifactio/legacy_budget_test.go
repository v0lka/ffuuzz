package artifactio

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"ffuuzz/internal/model"
)

func TestLegacyCleanupReturnsRetainedCapacity(t *testing.T) {
	for _, legacy := range []string{"", "old"} {
		t.Run("bytes-"+legacy, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.Mkdir(filepath.Join(dir, "a"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "a/1.json.tmp"), []byte(legacy), 0600); err != nil {
				t.Fatal(err)
			}
			budget, err := NewBudget(dir, 4, 2)
			if err != nil {
				t.Fatal(err)
			}
			// Publishing removes a counted predecessor and makes room for evidence.
			for _, name := range []string{"a/1.json", "a/2.json"} {
				if err := budget.Write(context.Background(), name, []byte("x")); err != nil {
					t.Fatal("legacy capacity was not released", name, err)
				}
			}
			if err := budget.Write(context.Background(), "a/3.json", []byte("x")); !errors.Is(err, model.ErrStorageLimit) {
				t.Fatal("cleanup released capacity twice", err)
			}
			restarted, err := NewBudget(dir, 4, 2)
			if err != nil || budget.bytes != restarted.bytes || budget.files != restarted.files {
				t.Fatal("live and scanned accounting differ", err, budget)
			}
		})
	}
}

func TestLegacyCleanupKeepsCapacityUntilRemovalSucceeds(t *testing.T) {
	for _, fail := range []string{"a", ".", "remove"} {
		t.Run(fail, func(t *testing.T) {
			dir := t.TempDir()
			legacy := filepath.Join(dir, "a/1.json.tmp")
			if err := os.MkdirAll(filepath.Dir(legacy), 0700); err != nil {
				t.Fatal(err)
			}
			// A nonempty legacy directory makes cleanup fail without permissions tricks.
			if fail == "remove" {
				if err := os.Mkdir(legacy, 0700); err != nil {
					t.Fatal(err)
				}
				legacy = filepath.Join(legacy, "child")
			}
			if err := os.WriteFile(legacy, []byte("old"), 0600); err != nil {
				t.Fatal(err)
			}
			budget, err := NewBudget(dir, 5, 3)
			if err != nil {
				t.Fatal(err)
			}
			budget.syncDirectory = func(root *os.Root, name string) error {
				if name == fail {
					return errors.New("directory sync failed")
				}
				return syncPublicationDirectory(root, name)
			}
			if err := budget.Write(context.Background(), "a/1.json", []byte("x")); err == nil {
				t.Fatal("failed commit or cleanup reported success")
			}
			if budget.bytes != 4 || budget.files != 2 {
				t.Fatal("failed cleanup freed retained evidence", budget)
			}
			if _, err := os.Stat(legacy); err != nil {
				t.Fatal("failed publication removed legacy evidence", err)
			}
		})
	}
}
