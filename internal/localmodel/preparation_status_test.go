package localmodel

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/llm"
	"ffuuzz/internal/ml"
	"ffuuzz/internal/model"
)

func TestManagedEmbeddingPreparationStatusUsesActualManager(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		supported, available bool
		closed               bool
		code                 string
	}{
		{"unsupported_missing", false, false, false, "EMBEDDING_PLATFORM_UNSUPPORTED"},
		{"unsupported_registered", false, true, false, "EMBEDDING_PLATFORM_UNSUPPORTED"},
		{"not_prepared", true, false, false, "EMBEDDING_MODEL_NOT_PREPARED"},
		{"prepared_unloaded", true, true, false, ""},
		{"closed", true, true, true, "EMBEDDING_PROVIDER_UNAVAILABLE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// An absent cache makes any attempted launch or file preparation observable.
			m := &Manager{root: filepath.Join(t.TempDir(), "absent-cache"), supported: tc.supported,
				closed: tc.closed, model: EmbeddingModel(),
				status: Status{Supported: tc.supported, ModelAvailable: tc.available, State: "stopped"}}
			identity := model.EmbeddingIdentity{Model: m.model.ID, Digest: strings.Repeat("a", 64), Dimension: 32}
			provider := llm.NewManagedEmbeddings(m, identity, m.CheckPrepared)
			before := m.Status()
			got, err := provider.Identity(context.Background())
			if tc.code == "" {
				if err != nil || got != identity || !provider.Prepared() || !m.Prepared() {
					t.Fatal("an unloaded prepared model lost its identity", got, err)
				}
			} else {
				var failure *ml.ProviderError
				if !errors.As(err, &failure) || failure.Code != tc.code || got != (model.EmbeddingIdentity{}) || provider.Prepared() || m.Prepared() {
					t.Fatal("preparation status lost its safe category", got, err)
				}
				_, err = provider.Embed(context.Background(), []string{"fixture evidence"})
				if !errors.As(err, &failure) || failure.Code != tc.code {
					t.Fatal("inference did not retain the preparation failure", err)
				}
			}
			if !reflect.DeepEqual(before, m.Status()) || m.process != nil || m.endpoint != "" || m.socket != "" {
				t.Fatal("preparation status changed the manager or allocated an engine")
			}
			if _, err := os.Stat(m.root); !os.IsNotExist(err) {
				t.Fatal("preparation status created its absent cache", err)
			}
		})
	}
}

func TestManagedEmbeddingIdentityCancellationPrecedesPreparation(t *testing.T) {
	m := &Manager{supported: false}
	p := llm.NewManagedEmbeddings(m, model.EmbeddingIdentity{}, m.CheckPrepared)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := p.Identity(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal("unsupported platform hid cancellation", err)
	}
	ctx, cancel = context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	if _, err := p.Identity(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("unsupported platform hid the deadline", err)
	}
}

func TestManagedEmbeddingIdentityRechecksCancellationAfterStatus(t *testing.T) {
	for _, supported := range []bool{false, true} {
		m := &Manager{supported: supported, status: Status{ModelAvailable: true}}
		ctx, cancel := context.WithCancel(context.Background())
		p := llm.NewManagedEmbeddings(m, model.EmbeddingIdentity{}, func() error {
			err := m.CheckPrepared()
			cancel()
			return err
		})
		if _, err := p.Identity(ctx); !errors.Is(err, context.Canceled) {
			t.Fatal("status observation hid concurrent cancellation", err)
		}
	}
}
