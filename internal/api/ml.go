package api

import "github.com/gin-gonic/gin"

// Read server-owned provider capability without accepting a model endpoint.
func (s *Server) mlCapabilities(c *gin.Context) {
	c.JSON(200, s.learningOps.MLCapabilities(c.Request.Context()))
}
