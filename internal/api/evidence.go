package api

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

// getFindingEvidence is a local preparation/read operation, also available when
// analysis is disabled. It neither invokes an analyzer nor modifies the finding.
func (s *Server) getFindingEvidence(c *gin.Context) {
	evidence, err := s.findingOps.FindingEvidence(c.Request.Context(), c.Param("id"))
	s.operationResponse(c, http.StatusOK, evidence, err)
}
