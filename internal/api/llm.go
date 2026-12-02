package api

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

// analyzeFinding triggers LLM analysis for a single finding.
func (s *Server) analyzeFinding(c *gin.Context) {
	analysis, err := s.analysisOps.AnalyzeFinding(c.Request.Context(), c.Param("id"))
	s.operationResponse(c, http.StatusOK, analysis, err)
}
