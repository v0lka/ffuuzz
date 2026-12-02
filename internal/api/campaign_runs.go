package api

import (
	"ffuuzz/internal/operations"
	"github.com/gin-gonic/gin"
	"net/http"
)

// Repetition has the same durable acceptance contract as an ordinary start.
func (s *Server) repeatCampaignRun(c *gin.Context) {
	id, ok := requireUUIDParam(c, "id")
	if !ok {
		return
	}
	run, ok := requireUUIDParam(c, "run")
	if !ok {
		return
	}
	if len(c.Request.Header.Values("Idempotency-Key")) != 1 {
		errorResponse(c, http.StatusBadRequest, "INVALID_REQUEST_KEY", "one Idempotency-Key header is required")
		return
	}
	result, err := s.campaignCommands.SubmitRunRepeat(c.Request.Context(), operations.RepeatRunAction{CampaignID: id, RunID: run, RequestKey: c.GetHeader("Idempotency-Key")})
	if err == nil && result != nil {
		c.Header("Location", "/api/v1/operations/"+result.ID)
	}
	s.privateOperationResponse(c, http.StatusAccepted, result, err)
}

// Remove sensitive inputs independently from counters and finding history.
func (s *Server) deleteRunInputs(c *gin.Context) {
	err := s.campaignCommands.DeleteRunInputs(c.Request.Context(), c.Param("id"), c.Param("run"))
	if err != nil {
		s.operationResponse(c, http.StatusNoContent, nil, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// Run history is read-only and follows the same access and pagination rules as campaigns.
func (s *Server) campaignRuns(c *gin.Context) {
	limit, offset, ok := s.parsePagination(c)
	if !ok {
		return
	}
	runs, err := s.campaignQueries.CampaignRuns(c.Request.Context(), c.Param("id"), limit, offset)
	s.operationResponse(c, http.StatusOK, runs, err)
}
func (s *Server) campaignRun(c *gin.Context) {
	run, err := s.campaignQueries.CampaignRun(c.Request.Context(), c.Param("id"), c.Param("run"))
	s.operationResponse(c, http.StatusOK, run, err)
}

func (s *Server) findingOccurrences(c *gin.Context) {
	limit, offset, ok := s.parsePagination(c)
	if !ok {
		return
	}
	rows, err := s.findingOps.FindingOccurrences(c.Request.Context(), c.Param("id"), limit, offset)
	s.operationResponse(c, http.StatusOK, rows, err)
}
