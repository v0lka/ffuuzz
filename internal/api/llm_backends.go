package api

import (
	"net/http"

	"ffuuzz/internal/model"
	"github.com/gin-gonic/gin"
)

// Advertise only immutable capabilities, never provider addresses or secrets.
func (s *Server) llmBackends(c *gin.Context) {
	c.JSON(http.StatusOK, llmBackendsView{Backends: append([]model.LLMBackendInfo{}, s.backendsOps.LLMBackends()...)})
}
