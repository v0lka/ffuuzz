package api

import (
	"net/http"

	"ffuuzz/internal/model"
	"github.com/gin-gonic/gin"
)

// Training is explicit, bounded and independent of LLM provider settings.
func (s *Server) trainMLTriage(c *gin.Context) {
	if c.ContentType() != "application/json" {
		errorResponse(c, 415, "INVALID_CONTENT_TYPE", "expected application/json")
		return
	}
	var in *model.MLTriageTrainingInput
	if !bindStrictJSON(c, &in, 16<<10, "expected one ML training JSON object", "ML training selection exceeds 16 KiB") {
		return
	}
	r, err := s.learningOps.TrainMLTriage(c.Request.Context(), c.Param("id"), *in)
	s.privateOperationResponse(c, http.StatusCreated, r, err)
}

// Predictions remain separate from finding confirmation, severity and human labels.
func (s *Server) runMLTriage(c *gin.Context) {
	if c.ContentType() != "application/json" {
		errorResponse(c, 415, "INVALID_CONTENT_TYPE", "expected application/json")
		return
	}
	var in *model.MLTriageRunInput
	if !bindStrictJSON(c, &in, 16<<10, "expected one ML triage selection JSON object", "ML triage selection exceeds 16 KiB") {
		return
	}
	r, err := s.learningOps.RunMLTriage(c.Request.Context(), c.Param("id"), *in)
	s.privateOperationResponse(c, http.StatusCreated, r, err)
}

func (s *Server) getMLTriageModel(c *gin.Context) {
	r, err := s.learningOps.MLTriageModel(c.Request.Context(), c.Param("model_id"))
	s.privateOperationResponse(c, http.StatusOK, r, err)
}

func (s *Server) getMLTriageRun(c *gin.Context) {
	r, err := s.learningOps.MLTriageRun(c.Request.Context(), c.Param("run_id"))
	s.privateOperationResponse(c, http.StatusOK, r, err)
}
