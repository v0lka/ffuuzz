package api

import (
	"context"

	"ffuuzz/internal/model"
	"github.com/gin-gonic/gin"
)

// requireCampaign preserves the caller's deadline and endpoint-specific error code.
func (s *Server) requireCampaign(c *gin.Context, ctx context.Context, id, errorCode string) *model.Campaign {
	campaign, err := s.campaignQueries.Campaign(ctx, id)
	if err != nil {
		s.operationStoreError(c, errorCode, err)
		return nil
	}
	return campaign
}
