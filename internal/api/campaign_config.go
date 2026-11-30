package api

import (
	"net/http"

	"ffuuzz/internal/controlapi"
	"github.com/gin-gonic/gin"
)

// getCampaignConfig returns the configuration of a campaign.
func (s *Server) getCampaignConfig(c *gin.Context) {
	id, ok := requireUUIDParam(c, "id")
	if !ok {
		return
	}

	campaign := s.requireCampaign(c, c.Request.Context(), id, "GET_FAILED")
	if campaign == nil {
		return
	}

	revision, err := campaign.Config.Revision()
	if err != nil {
		s.internalError(c, "GET_FAILED", err)
		return
	}
	c.JSON(http.StatusOK, controlapi.Config(campaign.Config, revision))
}
