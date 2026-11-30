package artifactio

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// Trigger a real cancellation at a deterministic traversal boundary.
type scanCancellation struct {
	context.Context
	cancel context.CancelFunc
	checks int
	limit  int
}

func (c *scanCancellation) Err() error {
	c.checks++
	if c.checks >= c.limit {
		c.cancel()
	}
	return c.Context.Err()
}

func TestArtifactScansHonorCancellation(t *testing.T) {
	for _, during := range []bool{false, true} {
		t.Run(map[bool]string{false: "before", true: "during"}[during], func(t *testing.T) {
			dir := t.TempDir()
			staging := filepath.Join(dir, ".publish-aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa")
			if err := os.WriteFile(staging, []byte("retained until cleanup"), 0600); err != nil {
				t.Fatal(err)
			}
			newContext := func() context.Context {
				ctx, cancel := context.WithCancel(context.Background())
				t.Cleanup(cancel)
				if !during {
					cancel()
					return ctx
				}
				return &scanCancellation{Context: ctx, cancel: cancel, limit: 3}
			}
			if err := CleanupTemporaryContext(newContext(), dir); !errors.Is(err, context.Canceled) {
				t.Fatal("cleanup ignored cancellation", err)
			}
			if _, err := os.Stat(staging); err != nil {
				t.Fatal("cancelled cleanup removed a staging file", err)
			}
			budget, err := NewBudgetContext(newContext(), dir, 1000, 10)
			if budget != nil || !errors.Is(err, context.Canceled) {
				t.Fatal("cancelled scan exposed a partial budget", budget, err)
			}
		})
	}
}
