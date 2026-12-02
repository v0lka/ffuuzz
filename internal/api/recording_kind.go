package api

import (
	"ffuuzz/internal/operations"
	"github.com/gin-gonic/gin"
	"net/http"
)

// classifyRecording adapts an explicit interpretation of existing captured data.
func (s *Server) classifyRecording(c *gin.Context) {
	id, ok := requireUUIDParam(c, "id")
	if !ok {
		return
	}
	var input operations.RecordingKindInput
	if err := decodeRequestJSON(c, &input, 4096, false, false); err != nil {
		errorResponse(c, http.StatusBadRequest, "INVALID_BODY", "kind must be independent or scenario")
		return
	}
	session, err := s.recordingOps.ClassifyRecording(c.Request.Context(), id, input)
	if err != nil {
		s.operationError(c, err)
		return
	}
	c.JSON(http.StatusOK, session)
}
