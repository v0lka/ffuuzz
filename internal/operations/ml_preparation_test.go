package operations

import (
	"context"
	"strings"
	"testing"

	"ffuuzz/internal/ml"
	"ffuuzz/internal/model"
)

type preparationCapabilityEmbedding struct {
	code                      string
	identityCalls, embedCalls int
}

func (p *preparationCapabilityEmbedding) Prepared() bool { return p.code == "" }
func (p *preparationCapabilityEmbedding) Identity(ctx context.Context) (model.EmbeddingIdentity, error) {
	p.identityCalls++
	if err := ctx.Err(); err != nil {
		return model.EmbeddingIdentity{}, err
	}
	if p.code != "" {
		return model.EmbeddingIdentity{}, &ml.ProviderError{Code: p.code}
	}
	return model.EmbeddingIdentity{Model: "reviewed-embedding", Digest: strings.Repeat("a", 64), Dimension: 32}, nil
}
func (p *preparationCapabilityEmbedding) Embed(context.Context, []string) ([][]float64, error) {
	p.embedCalls++
	return nil, &ml.ProviderError{Code: "EMBEDDING_PROVIDER_UNAVAILABLE"}
}

func TestOwnedEmbeddingCapabilitiesKeepPreparationReasonWithoutInference(t *testing.T) {
	for _, code := range []string{"EMBEDDING_PLATFORM_UNSUPPORTED", "EMBEDDING_MODEL_NOT_PREPARED", "EMBEDDING_PROVIDER_UNAVAILABLE", ""} {
		t.Run(code, func(t *testing.T) {
			provider := &preparationCapabilityEmbedding{code: code}
			s := NewEphemeral(Config{EmbeddingsEnabled: true, Embeddings: provider})
			defer func() { _ = s.Close(context.Background()) }()
			c := s.MLCapabilities(context.Background())
			if c.Embeddings.ReasonCode != code || c.Embeddings.Available != (code == "") || provider.identityCalls != 1 || provider.embedCalls != 0 {
				t.Fatal("owned capability hid its preparation reason or probed inference", c, provider)
			}
			if code != "" {
				provider.code = ""
				if next := s.MLCapabilities(context.Background()); !next.Embeddings.Available || next.Embeddings.ReasonCode != "" || provider.embedCalls != 0 {
					t.Fatal("status retained a stale preparation failure or launched inference", next)
				}
			}
		})
	}
}

func TestOwnedEmbeddingCapabilitiesKeepDisabledAndPausedAdmission(t *testing.T) {
	for _, paused := range []bool{false, true} {
		provider := &preparationCapabilityEmbedding{code: "EMBEDDING_PLATFORM_UNSUPPORTED"}
		s := NewEphemeral(Config{EmbeddingsEnabled: paused, MLPaused: paused, Embeddings: provider})
		c := s.MLCapabilities(context.Background())
		_ = s.Close(context.Background())
		if c.Embeddings.Available || provider.identityCalls != 0 || provider.embedCalls != 0 || (paused && c.Embeddings.State != "paused") || (!paused && c.Embeddings.State != "disabled") {
			t.Fatal("disabled or paused embeddings admitted a status probe", c)
		}
	}
}
