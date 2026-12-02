package api

import (
	"ffuuzz/internal/operations"
	"github.com/gin-gonic/gin"
	"net/http"
)

func (s *Server) getFindingFeatures(c *gin.Context) {
	data, err := s.learningOps.FindingFeatures(c.Request.Context(), c.Param("id"))
	s.operationResponse(c, http.StatusOK, data, err)
}
func (s *Server) reviewFinding(c *gin.Context) {
	var in operations.ReviewInput
	if err := decodeRequestJSON(c, &in, 8192, false, false); err != nil {
		errorResponse(c, http.StatusBadRequest, "INVALID_BODY", "a valid review JSON object is required")
		return
	}
	r, err := s.learningOps.ReviewFinding(c.Request.Context(), c.Param("id"), in)
	s.operationResponse(c, http.StatusCreated, r, err)
}

func (s *Server) getFindingAnalysis(c *gin.Context) {
	r, err := s.analysisOps.AnalysisInput(c.Request.Context(), c.Param("id"), c.Param("analysis_id"))
	s.operationResponse(c, http.StatusOK, r, err)
}
