package api

import (
	"net/http"

	"ffuuzz/internal/model"
	"github.com/gin-gonic/gin"
)

// Report generation is an explicit action, independent of deterministic export.
func (s *Server) startLLMReport(c *gin.Context) {
	if c.ContentType() != "application/json" {
		errorResponse(c, http.StatusUnsupportedMediaType, "INVALID_CONTENT_TYPE", "expected application/json")
		return
	}
	var in *model.LLMReportInput
	if !bindStrictJSON(c, &in, 16<<10, "expected one report selection JSON object", "report selection exceeds 16 KiB") {
		return
	}
	r, err := s.analysisOps.StartLLMReport(c.Request.Context(), c.Param("id"), c.GetHeader("Idempotency-Key"), *in)
	s.privateOperationResponse(c, http.StatusAccepted, r, err)
}

// Result text is inert data; these reads never call the model.
func (s *Server) getLLMReport(c *gin.Context) {
	r, err := s.analysisOps.LLMReport(c.Request.Context(), c.Param("report_id"))
	s.privateOperationResponse(c, http.StatusOK, r, err)
}

func (s *Server) cancelLLMReport(c *gin.Context) {
	r, err := s.analysisOps.CancelLLMReport(c.Request.Context(), c.Param("report_id"))
	s.privateOperationResponse(c, http.StatusOK, r, err)
}

// History uses the existing plain-array/204 list convention with private caching.
func (s *Server) listLLMReports(c *gin.Context) {
	limit, offset, ok := s.parsePagination(c)
	if !ok {
		return
	}
	r, err := s.analysisOps.LLMReportHistory(c.Request.Context(), c.Param("id"), limit, offset)
	if err != nil {
		s.operationError(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	listResponse(c, r)
}
