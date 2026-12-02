package api

import (
	"net/http"

	"ffuuzz/internal/model"
	"ffuuzz/internal/mutate"
	"ffuuzz/internal/operations"
	"github.com/gin-gonic/gin"
)

// Catalog policy belongs to mutate; this handler preserves the public response shape.
func (s *Server) mutationCatalog(c *gin.Context) {
	c.JSON(http.StatusOK, mutationCatalogView{Categories: mutate.OperatorCategories()})
}

// Shares the create/update validator; it has no persistence or engine effects.
func (s *Server) validateCampaignDraft(c *gin.Context) {
	var cfg model.CampaignConfig
	if err := decodeRequestJSON(c, &cfg, 2<<20, false, false); err != nil {
		errorResponse(c, http.StatusBadRequest, "INVALID_CONFIG", "invalid campaign configuration")
		return
	}
	if err := operations.ValidateCampaignConfig(&cfg); err != nil {
		errorResponse(c, http.StatusUnprocessableEntity, "INVALID_CONFIG", err.Error())
		return
	}
	if err := s.backendsOps.ValidateCampaignLLMConfig(cfg); err != nil {
		s.operationResponse(c, http.StatusOK, nil, err)
		return
	}
	c.JSON(http.StatusOK, cfg)
}
