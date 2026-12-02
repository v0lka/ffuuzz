package api

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"ffuuzz/internal/operations"
)

func curlSelection(c *gin.Context) operations.CURLSelection {
	selection := operations.CURLSelection{RequestID: c.Query("request_id")}
	if index, present := c.GetQuery("exchange_index"); present {
		selection.ExchangeIndex = &index
	}
	return selection
}

func (s *Server) exportRecordingCURL(c *gin.Context) {
	id, ok := requireUUIDParam(c, "id")
	if !ok {
		return
	}
	out, err := s.recordingOps.RecordingCURL(c.Request.Context(), id, curlSelection(c))
	s.privateOperationResponse(c, http.StatusOK, out, err)
}

func (s *Server) exportFindingCURL(c *gin.Context) {
	// Keep request bytes private even when evidence is unavailable.
	c.Header("Cache-Control", "no-store")
	id, ok := requireUUIDParam(c, "id")
	if !ok {
		return
	}
	out, err := s.findingOps.FindingCURL(c.Request.Context(), id, curlSelection(c))
	s.operationResponse(c, http.StatusOK, out, err)
}
