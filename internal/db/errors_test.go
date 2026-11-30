package db

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"github.com/lib/pq"
	"github.com/rs/zerolog"
)

// Only an exact application quota marker changes retry policy; private causes remain available locally.
func TestRepositoryMapsStorageLimitAndRetainsCause(t *testing.T) {
	for _, test := range []struct {
		name    string
		cause   *pq.Error
		wrapped bool
		quota   bool
	}{
		{"quota", &pq.Error{Code: "53100", Message: "FFUUZZ_STORAGE_LIMIT"}, false, true},
		{"wrapped quota", &pq.Error{Code: "53100", Message: "FFUUZZ_STORAGE_LIMIT"}, true, true},
		{"disk full", &pq.Error{Code: "53100", Message: "PRIVATE_DISK_DETAIL", Detail: "PRIVATE_PATH"}, false, false},
		{"wrapped disk full", &pq.Error{Code: "53100", Message: "PRIVATE_DISK_DETAIL"}, true, false},
		{"marker in detail only", &pq.Error{Code: "53100", Message: "PRIVATE_DISK_DETAIL", Detail: "FFUUZZ_STORAGE_LIMIT"}, false, false},
		{"marker with extra text", &pq.Error{Code: "53100", Message: "FFUUZZ_STORAGE_LIMIT PRIVATE_DETAIL"}, false, false},
		{"different SQL state", &pq.Error{Code: "23505", Message: "FFUUZZ_STORAGE_LIMIT"}, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			pool, mock := newTestDB(t)
			defer func() { _ = pool.Close() }()
			var injected error = test.cause
			if test.wrapped {
				injected = fmt.Errorf("PRIVATE_REPOSITORY_CONTEXT: %w", injected)
			}
			mock.ExpectExec("UPDATE campaigns SET tests_done").WillReturnError(injected)
			err := NewCampaignStore(pool, zerolog.Nop()).IncrementTests(context.Background(), "id", 1)
			var sqlErr *pq.Error
			if errors.Is(err, model.ErrStorageLimit) != test.quota || !errors.Is(err, injected) || !errors.As(err, &sqlErr) || sqlErr != test.cause {
				t.Fatal("repository lost error classification or private cause", err)
			}
			public := operations.PublicError(err)
			want := "OPERATION_FAILED"
			if test.quota {
				want = "STORAGE_LIMIT"
			}
			if public.Code != want || strings.Contains(public.Error(), "PRIVATE_") {
				t.Fatal("public storage error changed or disclosed a private detail", public)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Existing sentinels and ownership failures retain their original identity and precedence.
func TestStorageNormalizationPreservesKnownDomainErrors(t *testing.T) {
	for _, original := range []error{nil, model.ErrStorageLimit, errors.Join(ErrRuntimeOwnershipLost, &pq.Error{Code: "53100", Message: "FFUUZZ_STORAGE_LIMIT"})} {
		err := original
		normalizeStorageError(&err)
		if err != original {
			t.Fatal("normalization changed a known domain failure", err)
		}
	}
}
