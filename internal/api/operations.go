package api

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"ffuuzz/internal/operations"
)

// Transport errors never echo internal SQL or filesystem errors to clients.
func (s *Server) operationError(c *gin.Context, err error) {
	e := operations.PublicError(err)
	status := operationHTTPStatus(e.Kind)
	// A bounded internal read has the same timeout semantics as its parent request.
	if e.Kind == operations.KindTimeout {
		s.logger.Warn().Str("error_code", e.Code).Msg("application operation timed out")
	} else if status >= http.StatusInternalServerError {
		s.logger.Error().Err(err).Msg("application operation failed")
	}
	errorResponse(c, status, e.Code, e.Message)
}

// Read durable acceptance without changing or repeating the underlying action.
func (s *Server) getOperation(c *gin.Context) {
	result, err := s.jobsOps.Operation(c.Request.Context(), c.Param("id"))
	s.privateOperationResponse(c, http.StatusOK, result, err)
}
func (s *Server) exportFindings(c *gin.Context) {
	limit, offset, ok := s.parsePagination(c)
	if !ok {
		return
	}
	out, err := s.reportOps.Export(c.Request.Context(), operations.ExportInput{Format: c.DefaultQuery("format", "json"), Filter: operations.FindingFilter{
		CampaignID: c.Query("campaign_id"), Type: c.Query("type"), Status: c.Query("status"), Since: c.Query("since"),
		Severity: c.Query("severity"), ReviewLabel: c.Query("review_label"), ReviewPriority: c.Query("review_priority"),
		Limit: limit, Offset: offset,
	}})
	s.privateOperationResponse(c, http.StatusOK, out, err)
}

// Preserve endpoint-specific codes for storage failures while translating shared
// validation and missing-resource errors without another handler-level switch.
func (s *Server) operationStoreError(c *gin.Context, code string, err error) {
	var public *operations.Error
	if errors.As(err, &public) {
		s.operationError(c, err)
		return
	}
	s.internalError(c, code, err)
}

// Only the REST boundary assigns HTTP semantics to application errors.
func operationHTTPStatus(kind operations.ErrorKind) int {
	switch kind {
	case operations.KindInvalid:
		return http.StatusBadRequest
	case operations.KindUnauthenticated:
		return http.StatusUnauthorized
	case operations.KindForbidden:
		return http.StatusForbidden
	case operations.KindNotFound:
		return http.StatusNotFound
	case operations.KindConflict:
		return http.StatusConflict
	case operations.KindRequestTimeout:
		return http.StatusRequestTimeout
	case operations.KindTooLarge:
		return http.StatusRequestEntityTooLarge
	case operations.KindUnsupportedMedia:
		return http.StatusUnsupportedMediaType
	case operations.KindUnprocessable:
		return http.StatusUnprocessableEntity
	case operations.KindBusy:
		return http.StatusTooManyRequests
	case operations.KindCanceled:
		return 499
	case operations.KindNotImplemented:
		return http.StatusNotImplemented
	case operations.KindBadUpstream:
		return http.StatusBadGateway
	case operations.KindUnavailable:
		return http.StatusServiceUnavailable
	case operations.KindTimeout:
		return http.StatusGatewayTimeout
	case operations.KindStorageLimit:
		return http.StatusInsufficientStorage
	default:
		return http.StatusInternalServerError
	}
}
