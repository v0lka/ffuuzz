package operations

import (
	"context"
	"encoding/hex"
	"errors"
	"regexp"
	"sync"
	"time"

	"ffuuzz/internal/ml"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations/jobruntime"
)

// capabilityCache owns only cached provider metadata; taskSet owns probe admission.
type capabilityCache struct {
	mu    sync.Mutex
	value *model.MLCapabilities
	at    time.Time
}

var capabilityModelName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:/-]{0,127}$`)

// A ready capability carries the same bounded identity accepted by ML receipts.
func validCapabilityIdentity(id model.EmbeddingIdentity) bool {
	if !capabilityModelName.MatchString(id.Model) || len(id.Digest) != 64 || id.Dimension < 32 || id.Dimension > 4096 {
		return false
	}
	_, err := hex.DecodeString(id.Digest)
	return err == nil
}

// Readiness uses one fixed public probe, never a target response or a download.
func (s *LearningService) MLCapabilities(ctx context.Context) model.MLCapabilities {
	// A paused capability read never probes a provider or admits background work.
	if s.cfg.MLPaused {
		return model.MLCapabilities{SchemaVersion: 1, Advisory: true, Paused: true, ReasonCode: "ML_PAUSED", Embeddings: model.MLEmbeddingCapability{State: "paused", ReasonCode: "ML_PAUSED"}}
	}
	c := model.MLCapabilities{
		SchemaVersion: 1,
		Advisory:      true,
		IsolationForest: model.MLIsolationCapability{
			Available:            true,
			AlgorithmVersion:     ml.IsolationForestVersion,
			FeatureSchemaVersion: 1,
			MinSamples:           32,
			MaxSamples:           128,
			Trees:                64,
			Subsample:            64,
		},
		Embeddings: model.MLEmbeddingCapability{
			Provider: "",
			Enabled:  s.cfg.EmbeddingsEnabled,
			State:    "disabled",
		},
		Limits: model.MLCapabilityLimits{
			MaxBodyBytes:           ml.MaxEmbeddingBody,
			MaxBatch:               ml.MaxEmbeddingBatch,
			MaxCacheEntries:        32,
			FitTimeoutSeconds:      30,
			ProviderTimeoutSeconds: 0,
		},
	}

	if !s.cfg.EmbeddingsEnabled {
		return c
	}
	// Report the effective readiness budget, preserving the existing ten-second ceiling.
	timeoutSeconds := 10
	if s.cfg.EmbeddingsTimeoutSeconds > 0 {
		timeoutSeconds = min(s.cfg.EmbeddingsTimeoutSeconds, timeoutSeconds)
	}
	c.Limits.ProviderTimeoutSeconds = timeoutSeconds

	c.Embeddings.State = "unavailable"
	c.Embeddings.ReasonCode = "EMBEDDINGS_CONFIG_INVALID"

	if s.cfg.Embeddings == nil {
		return c
	}
	// An owned model advertises prepared assets without starting inference.
	if _, ok := s.cfg.Embeddings.(interface{ Prepared() bool }); ok {
		c.Embeddings.Provider = "llama.cpp"
		c.Embeddings.ReasonCode = "EMBEDDING_MODEL_NOT_PREPARED"
		id, err := s.cfg.Embeddings.Identity(ctx)
		if err != nil {
			c.Embeddings.ReasonCode = embeddingCapabilityFailureReason(err)
		} else if validCapabilityIdentity(id) {
			markEmbeddingReady(&c.Embeddings, id)
		}
		return c
	}

	cache := &s.capabilities
	cache.mu.Lock()
	if s.coordinator.Tasks.Context().Err() != nil {
		cache.mu.Unlock()
		c.Embeddings.ReasonCode = "SERVICE_SHUTDOWN"
		return c
	}
	if cache.value != nil && time.Since(cache.at) < 10*time.Second {
		cached := *cache.value
		cache.mu.Unlock()
		return cached
	}
	ctx, finish, taskErr := s.coordinator.Tasks.Begin(ctx, "ml_probe", 1, time.Duration(timeoutSeconds)*time.Second)
	cache.mu.Unlock()
	if taskErr != nil {
		c.Embeddings.ReasonCode = "CAPABILITY_CHECK_IN_PROGRESS"
		if errors.Is(taskErr, jobruntime.ErrClosed) {
			c.Embeddings.ReasonCode = "SERVICE_SHUTDOWN"
		}
		return c
	}
	defer finish()
	id, err := s.cfg.Embeddings.Identity(ctx)
	if err == nil && !validCapabilityIdentity(id) {
		err = &ml.ProviderError{Code: "EMBEDDING_IDENTITY_INVALID"}
	}
	if err == nil {
		err = ctx.Err()
	}

	if err == nil {
		var vectors [][]float64
		vectors, err = s.cfg.Embeddings.Embed(ctx, []string{"FFUUZZ local embedding readiness check."})
		if err == nil {
			if len(vectors) != 1 {
				err = &ml.ProviderError{Code: "EMBEDDING_RESPONSE_INVALID"}
			} else {
				_, err = ml.NormalizeEmbedding(vectors[0], id.Dimension)
				if err != nil {
					err = &ml.ProviderError{Code: "EMBEDDING_VECTOR_INVALID"}
				}
			}
		}
	}

	if err == nil {
		err = ctx.Err()
	}
	if err == nil {
		markEmbeddingReady(&c.Embeddings, id)
	} else {
		c.Embeddings.ReasonCode = embeddingCapabilityFailureReason(err)
	}

	cache.mu.Lock()
	cache.value = &c
	cache.at = time.Now()
	cache.mu.Unlock()
	return c
}

func embeddingCapabilityFailureReason(err error) string {
	code := "EMBEDDING_PROVIDER_UNAVAILABLE"
	var failure *ml.ProviderError
	if errors.As(err, &failure) {
		code = failure.Code
	}
	if errors.Is(err, context.DeadlineExceeded) {
		code = "EMBEDDING_TIMEOUT"
	}
	return code
}

func markEmbeddingReady(c *model.MLEmbeddingCapability, id model.EmbeddingIdentity) {
	c.Available = true
	c.State = "ready"
	c.ReasonCode = ""
	c.Model = id.Model
	c.ModelDigest = id.Digest
	c.Dimension = id.Dimension
}
