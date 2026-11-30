package db

import (
	"errors"

	"ffuuzz/internal/model"
	"github.com/lib/pq"
)

// Translate PostgreSQL details at the repository boundary; preserve private causes for logs.
func normalizeStorageError(err *error) {
	if *err == nil || errors.Is(*err, model.ErrStorageLimit) || errors.Is(*err, ErrRuntimeOwnershipLost) {
		return
	}
	// PostgreSQL also uses 53100 for disk_full; only our exact tag proves a quota rejection.
	var state *pq.Error
	if errors.As(*err, &state) && state.Code == "53100" && state.Message == "FFUUZZ_STORAGE_LIMIT" {
		*err = errors.Join(model.ErrStorageLimit, *err)
	}
}
