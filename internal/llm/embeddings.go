package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"ffuuzz/internal/ml"
	"ffuuzz/internal/model"
)

// ManagedEmbeddings uses the asset manager's private transport and model identity.
type ManagedEmbeddings struct {
	connection    ManagedConnection
	identity      model.EmbeddingIdentity
	checkPrepared func() error
	client        *http.Client
}

func NewManagedEmbeddings(connection ManagedConnection, identity model.EmbeddingIdentity, checkPrepared func() error) *ManagedEmbeddings {
	transport := newProviderHTTPTransport()
	transport.DialContext = connection.DialContext
	transport.DisableKeepAlives = true
	client := providerHTTPClientWithTransport(10*time.Second, transport)
	client.Transport = connection.Wrap(client.Transport)
	return &ManagedEmbeddings{connection: connection, identity: identity, checkPrepared: checkPrepared, client: client}
}

// Prepared is a status read. Only an embedding request can load the model.
func (p *ManagedEmbeddings) Prepared() bool { return p.checkPrepared() == nil }

// Identity preserves preparation failures without loading or verifying assets.
func (p *ManagedEmbeddings) Identity(ctx context.Context) (model.EmbeddingIdentity, error) {
	if err := ctx.Err(); err != nil {
		return model.EmbeddingIdentity{}, err
	}
	if err := p.checkPrepared(); err != nil {
		return model.EmbeddingIdentity{}, embeddingUnavailable(ctx, err)
	}
	if err := ctx.Err(); err != nil {
		return model.EmbeddingIdentity{}, err
	}
	return p.identity, nil
}

func (p *ManagedEmbeddings) Embed(ctx context.Context, texts []string) ([][]float64, error) {
	if len(texts) < 1 || len(texts) > ml.MaxEmbeddingBatch {
		return nil, &ml.ProviderError{Code: "EMBEDDING_INPUT_LIMIT"}
	}
	for _, text := range texts {
		if len(text) > ml.MaxEmbeddingBody {
			return nil, &ml.ProviderError{Code: "EMBEDDING_INPUT_LIMIT"}
		}
	}
	id, err := p.Identity(ctx)
	if err != nil {
		return nil, err
	}
	if err := p.connection.Ready(ctx); err != nil {
		return nil, embeddingUnavailable(ctx, err)
	}
	base, key, err := p.connection.Connection()
	if err != nil {
		return nil, embeddingUnavailable(ctx, err)
	}

	// Read one authenticated, bounded batch from the owned Unix socket.
	body, err := json.Marshal(struct {
		Model string   `json:"model"`
		Input []string `json:"input"`
	}{id.Model, texts})
	if err != nil {
		return nil, &ml.ProviderError{Code: "EMBEDDING_INPUT_LIMIT"}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/embeddings", bytes.NewReader(body))
	if err != nil {
		return nil, embeddingUnavailable(ctx, err)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	response, err := p.client.Do(req)
	if err != nil {
		return nil, embeddingUnavailable(ctx, err)
	}
	defer func() { _ = response.Body.Close() }()

	var result struct {
		Model string `json:"model"`
		Data  []struct {
			Index     *int      `json:"index"`
			Embedding []float64 `json:"embedding"`
		} `json:"data"`
	}
	invalid := &ml.ProviderError{Code: "EMBEDDING_RESPONSE_INVALID"}
	if response.StatusCode != http.StatusOK || json.NewDecoder(response.Body).Decode(&result) != nil || len(result.Data) != len(texts) {
		return nil, invalid
	}
	if result.Model != id.Model {
		return nil, &ml.ProviderError{Code: "EMBEDDING_MODEL_MISMATCH"}
	}
	vectors := make([][]float64, len(texts))
	for _, item := range result.Data {
		if item.Index == nil || *item.Index < 0 || *item.Index >= len(vectors) || vectors[*item.Index] != nil {
			return nil, invalid
		}
		vector, err := ml.NormalizeEmbedding(item.Embedding, id.Dimension)
		if err != nil {
			return nil, &ml.ProviderError{Code: "EMBEDDING_VECTOR_INVALID"}
		}
		vectors[*item.Index] = vector
	}
	return vectors, nil
}

func embeddingUnavailable(ctx context.Context, cause error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if errors.Is(cause, context.Canceled) {
		return context.Canceled
	}
	if errors.Is(cause, context.DeadlineExceeded) {
		return context.DeadlineExceeded
	}
	// Preserve finite provider categories without exposing response bodies or URLs.
	var code string
	var provider *model.LLMError
	if errors.As(cause, &provider) {
		code = provider.Code
	} else {
		var local interface{ ModelFailureCode() string }
		if errors.As(cause, &local) {
			code = local.ModelFailureCode()
		}
	}
	switch code {
	case "LLM_AUTH_FAILED":
		return &ml.ProviderError{Code: "EMBEDDING_AUTH_FAILED"}
	case "LLM_RATE_LIMITED", "LOCAL_MODEL_BUSY":
		return &ml.ProviderError{Code: "EMBEDDING_RATE_LIMITED"}
	case "LLM_MODEL_UNAVAILABLE":
		return &ml.ProviderError{Code: "EMBEDDING_MODEL_UNAVAILABLE"}
	case "MODEL_NOT_PREPARED":
		return &ml.ProviderError{Code: "EMBEDDING_MODEL_NOT_PREPARED"}
	case "UNSUPPORTED_PLATFORM":
		return &ml.ProviderError{Code: "EMBEDDING_PLATFORM_UNSUPPORTED"}
	case "CACHE_NOT_PRIVATE":
		return &ml.ProviderError{Code: "EMBEDDING_CACHE_NOT_PRIVATE"}
	case "CHECKSUM_MISMATCH", "RUNTIME_INTEGRITY_FAILED":
		return &ml.ProviderError{Code: "EMBEDDING_INTEGRITY_FAILED"}
	case "ENGINE_START_FAILED", "ENGINE_EXITED":
		return &ml.ProviderError{Code: "EMBEDDING_ENGINE_FAILED"}
	}
	return &ml.ProviderError{Code: "EMBEDDING_PROVIDER_UNAVAILABLE"}
}
