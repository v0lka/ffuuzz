package api

import (
	"net/http"

	"ffuuzz/internal/model"
	"github.com/gin-gonic/gin"
)

// Reuse normal API access controls; raw storage errors never cross this boundary.
func (s *Server) captureStatus(c *gin.Context) {
	if s.capture == nil {
		c.JSON(http.StatusOK, model.CaptureStatus{})
		return
	}
	c.JSON(http.StatusOK, s.capture.CaptureStatus())
}
