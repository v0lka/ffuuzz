package operations

import (
	"errors"
	"fmt"
)

// Preserve established command-specific failure codes and the original cause.
func storageError(err error, code string) error {
	if err == nil {
		return nil
	}
	if PublicError(err).Code == "STORAGE_LIMIT" {
		return err
	}
	var public *Error
	if errors.As(err, &public) {
		return err
	}
	return fmt.Errorf("%w: %w", Fail(code, "internal server error", KindInternal), err)
}
