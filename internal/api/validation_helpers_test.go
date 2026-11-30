package api

import (
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
)

// Validation is shared with MCP; HTTP only translates its error.
func validateCampaignConfig(cfg *model.CampaignConfig) error {
	return operations.ValidateCampaignConfig(cfg)
}
