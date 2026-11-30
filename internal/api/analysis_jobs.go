package api

import (
	"encoding/json"
	"errors"
	"ffuuzz/internal/model"
	"github.com/gin-gonic/gin"
	"io"
	"net/http"
)

// A successful POST accepts durable work; it does not own its cancellation.
func (s *Server) analyzeCampaign(c *gin.Context) {
	var in model.AnalysisBatchInput
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 512<<10)
	dec := json.NewDecoder(c.Request.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil && !errors.Is(err, io.EOF) {
		requestJSONError(c, err, "INVALID_BODY", "a valid analysis selection JSON object is required", "analysis selection exceeds 512 KiB")
		return
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		requestJSONError(c, err, "INVALID_BODY", "only one JSON object is allowed", "analysis selection exceeds 512 KiB")
		return
	}
	j, err := s.analysisOps.StartAnalysisBatch(c.Request.Context(), c.Param("id"), c.GetHeader("Idempotency-Key"), in)
	s.operationResponse(c, http.StatusAccepted, j, err)
}

// Durable reads remain available with model calls disabled after a restart.
func (s *Server) getAnalysisJob(c *gin.Context) {
	j, err := s.analysisOps.BatchJob(c.Request.Context(), c.Param("job_id"))
	s.operationResponse(c, http.StatusOK, j, err)
}
func (s *Server) cancelAnalysisJob(c *gin.Context) {
	j, err := s.analysisOps.CancelAnalysisBatch(c.Request.Context(), c.Param("job_id"))
	s.operationResponse(c, http.StatusOK, j, err)
}
func (s *Server) retryAnalysisJob(c *gin.Context) {
	j, err := s.analysisOps.RetryAnalysisBatch(c.Request.Context(), c.Param("job_id"), c.GetHeader("Idempotency-Key"))
	s.operationResponse(c, http.StatusAccepted, j, err)
}
