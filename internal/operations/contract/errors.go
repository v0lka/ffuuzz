// Package contract defines application errors and identities without runtime dependencies.
package contract

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"ffuuzz/internal/model"
)

const MaxImportBytes = 10 << 20
const MaxOutputBytes = 256 << 10

// Error deliberately contains only a public code/message, never a DB or path error.
type Error struct {
	Code    string
	Message string
	Kind    ErrorKind
}

func (e *Error) Error() string                        { return e.Code + ": " + e.Message }
func Fail(code, message string, kind ErrorKind) error { return &Error{code, message, kind} }
func PublicError(err error) *Error {
	var e *Error
	if errors.Is(err, model.ErrStorageLimit) {
		return &Error{"STORAGE_LIMIT", "storage budget reached; free space or increase the configured limit", KindStorageLimit}
	}
	if errors.As(err, &e) {
		return e
	}
	if errors.Is(err, context.Canceled) {
		return &Error{"CANCELED", "request canceled", KindCanceled}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return &Error{"TIMEOUT", "request timed out", KindTimeout}
	}
	// Only recognized model failures cross the public boundary; upstream text stays private.
	var llm *model.LLMError
	if errors.As(err, &llm) {
		switch llm.Code {
		case "LLM_AUTH_FAILED", "LLM_REQUEST_FAILED":
			return &Error{llm.Code, llm.Error(), KindBadUpstream}
		case "LLM_UNAVAILABLE", "LLM_MODEL_UNAVAILABLE":
			return &Error{llm.Code, llm.Error(), KindUnavailable}
		case "LLM_RATE_LIMITED":
			return &Error{llm.Code, llm.Error(), KindBusy}
		case "LLM_REPORT_TOO_LARGE", "LLM_INPUT_TOO_LARGE":
			return &Error{llm.Code, llm.Error(), KindUnprocessable}
		}
	}
	return &Error{"OPERATION_FAILED", "operation could not be completed", KindInternal}
}

// NormalizeID keeps equivalent UUID spellings on the same runtime resource key.
func NormalizeID(id string) (string, error) {
	parsed, err := uuid.Parse(id)
	if err != nil {
		return "", Fail("INVALID_ID", "a valid UUID is required", KindInvalid)
	}
	return parsed.String(), nil
}

func ValidateID(id string) error {
	_, err := NormalizeID(id)
	return err
}
