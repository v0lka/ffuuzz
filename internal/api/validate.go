package api

import (
	"net/http"
	"regexp"

	"ffuuzz/internal/operations"
	"github.com/gin-gonic/gin"
)

// requestIDRegex validates the X-Request-ID header format.
// Allows alphanumeric characters and hyphens, with a max length of 64 chars.
// This prevents log injection attacks from malicious header values.
var requestIDRegex = regexp.MustCompile(`^[a-zA-Z0-9\-]{1,64}$`)

// requireUUIDParam extracts a path parameter and validates it as a UUID.
// Returns the canonical value and true on success. On failure it writes a 400 response
// and returns ("", false) so the caller can return early.
func requireUUIDParam(c *gin.Context, paramName string) (string, bool) {
	// Normalize once before either storage lookups or in-memory task lookups.
	id, err := operations.NormalizeID(c.Param(paramName))
	if err != nil {
		errorResponse(c, http.StatusBadRequest, "INVALID_ID", paramName+" must be a valid UUID")
		return "", false
	}
	return id, true
}

// ValidateRequestID checks if the provided request ID is safe for logging.
// Returns true if the ID contains only alphanumeric characters and hyphens,
// and is within the acceptable length range (1-64 characters).
func ValidateRequestID(id string) bool {
	return requestIDRegex.MatchString(id)
}
