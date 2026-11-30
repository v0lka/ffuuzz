package operations

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/model"
)

type genericCapabilityProvider struct {
	identityCalls, embedCalls int
	deadline                  time.Duration
	err                       error
	waitForDeadline           bool
	identity                  *model.EmbeddingIdentity
}

func (p *genericCapabilityProvider) Identity(ctx context.Context) (model.EmbeddingIdentity, error) {
	p.identityCalls++
	if deadline, ok := ctx.Deadline(); ok {
		p.deadline = time.Until(deadline)
	}
	if p.identity != nil {
		return *p.identity, nil
	}
	return model.EmbeddingIdentity{Model: "generic-local/embedding-v1", Digest: strings.Repeat("b", 64), Dimension: 64}, nil
}

func (p *genericCapabilityProvider) Embed(ctx context.Context, _ []string) ([][]float64, error) {
	p.embedCalls++
	if p.waitForDeadline {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if p.err != nil {
		return nil, p.err
	}
	v := make([]float64, 64)
	v[0] = 1
	return [][]float64{v}, nil
}

// Provider names are optional metadata; availability is a bounded live capability.
func TestMLCapabilitiesGenericProviderContract(t *testing.T) {
	for _, scenario := range []string{"disabled", "enabled_not_configured", "ready_generic", "unavailable", "paused", "explicit_timeout", "bounded_timeout", "negative_timeout"} {
		t.Run(scenario, func(t *testing.T) {
			provider := &genericCapabilityProvider{}
			cfg := Config{EmbeddingsEnabled: true, Embeddings: provider}
			wantState, wantCode, wantTimeout, wantCalls := "ready", "", 10, 1
			switch scenario {
			case "disabled":
				cfg.EmbeddingsEnabled = false
				cfg.EmbeddingsTimeoutSeconds = -1
				wantState, wantTimeout, wantCalls = "disabled", 0, 0
			case "enabled_not_configured":
				cfg.Embeddings = nil
				wantState, wantCode, wantCalls = "unavailable", "EMBEDDINGS_CONFIG_INVALID", 0
			case "unavailable":
				provider.err = errors.New("PRIVATE_PROVIDER_URL_OR_BODY")
				wantState, wantCode = "unavailable", "EMBEDDING_PROVIDER_UNAVAILABLE"
			case "paused":
				cfg.MLPaused = true
				wantState, wantCode, wantTimeout, wantCalls = "paused", "ML_PAUSED", 0, 0
			case "explicit_timeout":
				cfg.EmbeddingsTimeoutSeconds = 3
				wantTimeout = 3
			case "bounded_timeout":
				cfg.EmbeddingsTimeoutSeconds = 120
			case "negative_timeout":
				cfg.EmbeddingsTimeoutSeconds = -1
			}
			service := NewEphemeral(cfg)
			defer func() { _ = service.Close(context.Background()) }()
			c := service.MLCapabilities(context.Background())
			again := service.MLCapabilities(context.Background())
			if c.Embeddings.State != wantState || c.Embeddings.ReasonCode != wantCode || c.Limits.ProviderTimeoutSeconds != wantTimeout || again.Embeddings.State != wantState {
				t.Fatalf("incorrect capability state or effective timeout: %+v", c)
			}
			if c.Embeddings.Provider != "" || c.Embeddings.Available != (wantState == "ready") || c.Embeddings.Enabled != (wantState != "paused" && wantState != "disabled") {
				t.Fatalf("generic provider was named or its readiness was misreported: %+v", c.Embeddings)
			}
			if provider.identityCalls != wantCalls || provider.embedCalls != wantCalls {
				t.Fatalf("unexpected provider probes: identity=%d embed=%d want=%d", provider.identityCalls, provider.embedCalls, wantCalls)
			}
			if wantCalls > 0 && (provider.deadline <= 0 || provider.deadline > time.Duration(wantTimeout)*time.Second) {
				t.Fatal("advertised timeout was not applied to the live probe", provider.deadline)
			}
			if wantState == "ready" && (c.Embeddings.Model != "generic-local/embedding-v1" || c.Embeddings.ModelDigest != strings.Repeat("b", 64) || c.Embeddings.Dimension != 64) {
				t.Fatal("generic provider identity was lost", c.Embeddings)
			}
			wire, err := json.Marshal(c)
			if err != nil || strings.Contains(string(wire), "PRIVATE_") || strings.Contains(string(wire), "ollama") || strings.Contains(string(wire), "sp4rk") {
				t.Fatal("capability metadata leaked details or invented a backend", string(wire), err)
			}
		})
	}
}

func TestMLCapabilitiesEnforcesEffectiveProviderTimeout(t *testing.T) {
	provider := &genericCapabilityProvider{waitForDeadline: true}
	service := NewEphemeral(Config{EmbeddingsEnabled: true, Embeddings: provider, EmbeddingsTimeoutSeconds: 1})
	defer func() { _ = service.Close(context.Background()) }()
	c := service.MLCapabilities(context.Background())
	if c.Embeddings.Available || c.Embeddings.State != "unavailable" || c.Embeddings.ReasonCode != "EMBEDDING_TIMEOUT" || c.Limits.ProviderTimeoutSeconds != 1 {
		t.Fatal("provider call exceeded or misreported the effective timeout", c)
	}
}

// Invalid metadata cannot become ready merely because the returned vector normalizes.
func TestMLCapabilitiesRejectsInvalidIdentityBeforeProbe(t *testing.T) {
	for _, scenario := range []string{"empty_model", "empty_digest", "malformed_model", "malformed_digest", "dimension_below_min", "dimension_above_max"} {
		t.Run(scenario, func(t *testing.T) {
			id := model.EmbeddingIdentity{Model: "generic-local/embedding-v1", Digest: strings.Repeat("b", 64), Dimension: 64}
			switch scenario {
			case "empty_model":
				id.Model = ""
			case "empty_digest":
				id.Digest = ""
			case "malformed_model":
				id.Model = "https://PRIVATE_MODEL?token=SECRET"
			case "malformed_digest":
				id.Digest = strings.Repeat("z", 64)
			case "dimension_below_min":
				id.Dimension = 31
			case "dimension_above_max":
				id.Dimension = 4097
			}
			provider := &genericCapabilityProvider{identity: &id}
			service := NewEphemeral(Config{EmbeddingsEnabled: true, Embeddings: provider})
			defer func() { _ = service.Close(context.Background()) }()
			for range 2 {
				c := service.MLCapabilities(context.Background())
				if c.Embeddings.Available || c.Embeddings.State != "unavailable" || c.Embeddings.ReasonCode != "EMBEDDING_IDENTITY_INVALID" || c.Limits.ProviderTimeoutSeconds != 10 {
					t.Fatal("invalid embedding identity was advertised as ready", c)
				}
				if c.Embeddings.Provider != "" || c.Embeddings.Model != "" || c.Embeddings.ModelDigest != "" || c.Embeddings.Dimension != 0 {
					t.Fatal("invalid identity leaked into public capabilities", c.Embeddings)
				}
			}
			if provider.identityCalls != 1 || provider.embedCalls != 0 {
				t.Fatal("invalid identity triggered embedding inference or bypassed the cache", provider.identityCalls, provider.embedCalls)
			}
		})
	}
}
