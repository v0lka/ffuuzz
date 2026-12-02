package localmodel

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"ffuuzz/internal/llm"
	"ffuuzz/internal/ml"
	"ffuuzz/internal/model"
)

func TestManagedEmbeddingStartupFailuresKeepSafeCategories(t *testing.T) {
	for _, tc := range []struct {
		name, code string
		cause      error
	}{
		{"unsupported", "EMBEDDING_PLATFORM_UNSUPPORTED", ErrUnsupported},
		{"cache_permissions", "EMBEDDING_CACHE_NOT_PRIVATE", ErrUnavailable},
		{"missing_registration", "EMBEDDING_MODEL_NOT_PREPARED", ErrUnavailable},
		{"weights_integrity", "EMBEDDING_INTEGRITY_FAILED", ErrIntegrity},
		{"runtime_integrity", "EMBEDDING_INTEGRITY_FAILED", ErrUnavailable},
		{"worker_command", "EMBEDDING_ENGINE_FAILED", ErrUnavailable},
		{"worker_start", "EMBEDDING_ENGINE_FAILED", ErrUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := fixtureManager(t)
			switch tc.name {
			case "unsupported":
				m.supported = false
			case "cache_permissions":
				if err := os.Chmod(m.root, 0777); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(m.root, 0700) })
			case "missing_registration":
				if err := os.Remove(filepath.Join(m.root, "model.json")); err != nil {
					t.Fatal(err)
				}
			case "weights_integrity":
				reg, err := m.readRegistration(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(reg.Path, []byte("modified"), 0600); err != nil {
					t.Fatal(err)
				}
			case "runtime_integrity":
				if err := os.WriteFile(filepath.Join(m.runtimeDir(), "injected"), []byte("modified"), 0600); err != nil {
					t.Fatal(err)
				}
			case "worker_command":
				m.workerCommand = func() (*exec.Cmd, io.WriteCloser, error) {
					return nil, nil, errors.New("PRIVATE_WORKER_DETAIL")
				}
			case "worker_start":
				m.workerCommand = func() (*exec.Cmd, io.WriteCloser, error) {
					control, err := os.CreateTemp(t.TempDir(), "control")
					return exec.Command(filepath.Join(t.TempDir(), "PRIVATE_MISSING_WORKER")), control, err
				}
			}
			if err := m.Ready(context.Background()); !errors.Is(err, tc.cause) {
				t.Fatal("startup changed its existing sentinel identity", err)
			}
			provider := llm.NewManagedEmbeddings(m, model.EmbeddingIdentity{Model: m.model.ID, Dimension: 32}, func() error { return nil })
			_, err := provider.Embed(context.Background(), []string{"fixture evidence"})
			var failure *ml.ProviderError
			if !errors.As(err, &failure) || failure.Code != tc.code || strings.Contains(err.Error(), "PRIVATE_") || strings.Contains(err.Error(), m.root) {
				t.Fatal("startup diagnostics were lost or exposed internal details", err)
			}
			if m.process != nil {
				t.Fatal("a failed readiness check left a model process running")
			}
		})
	}
}
