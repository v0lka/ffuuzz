package llm

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"ffuuzz/internal/ml"
	"ffuuzz/internal/model"
)

type localEmbeddingFailure string

func (e localEmbeddingFailure) Error() string            { return "PRIVATE_ENGINE_DETAIL" }
func (e localEmbeddingFailure) ModelFailureCode() string { return string(e) }

func TestEmbeddingFailuresPreserveSafeCategories(t *testing.T) {
	for _, tc := range []struct {
		cause error
		code  string
	}{
		{&model.LLMError{Code: "LLM_AUTH_FAILED"}, "EMBEDDING_AUTH_FAILED"},
		{&model.LLMError{Code: "LLM_RATE_LIMITED"}, "EMBEDDING_RATE_LIMITED"},
		{&model.LLMError{Code: "LLM_MODEL_UNAVAILABLE"}, "EMBEDDING_MODEL_UNAVAILABLE"},
		{localEmbeddingFailure("LOCAL_MODEL_BUSY"), "EMBEDDING_RATE_LIMITED"},
		{localEmbeddingFailure("MODEL_NOT_PREPARED"), "EMBEDDING_MODEL_NOT_PREPARED"},
		{localEmbeddingFailure("UNSUPPORTED_PLATFORM"), "EMBEDDING_PLATFORM_UNSUPPORTED"},
		{localEmbeddingFailure("CACHE_NOT_PRIVATE"), "EMBEDDING_CACHE_NOT_PRIVATE"},
		{localEmbeddingFailure("CHECKSUM_MISMATCH"), "EMBEDDING_INTEGRITY_FAILED"},
		{localEmbeddingFailure("RUNTIME_INTEGRITY_FAILED"), "EMBEDDING_INTEGRITY_FAILED"},
		{localEmbeddingFailure("ENGINE_START_FAILED"), "EMBEDDING_ENGINE_FAILED"},
		{localEmbeddingFailure("ENGINE_EXITED"), "EMBEDDING_ENGINE_FAILED"},
		{localEmbeddingFailure("PRIVATE_UNKNOWN_CODE"), "EMBEDDING_PROVIDER_UNAVAILABLE"},
		{fmt.Errorf("PRIVATE_URL"), "EMBEDDING_PROVIDER_UNAVAILABLE"},
	} {
		err := embeddingUnavailable(context.Background(), fmt.Errorf("PRIVATE_WRAPPER: %w", tc.cause))
		if public, ok := err.(*ml.ProviderError); !ok || public.Code != tc.code || strings.Contains(err.Error(), "PRIVATE_") {
			t.Fatal(err)
		}
	}
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded} {
		if got := embeddingUnavailable(context.Background(), fmt.Errorf("PRIVATE_URL: %w", cause)); got != cause {
			t.Fatal("wrapped diagnostics escaped", got)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := embeddingUnavailable(ctx, localEmbeddingFailure("ENGINE_START_FAILED")); !errors.Is(err, context.Canceled) {
		t.Fatal("a startup failure hid request cancellation", err)
	}
}
