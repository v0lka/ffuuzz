// Package api implements the Control API server.
package api

import (
	"errors"
	"net/http"

	"ffuuzz/internal/config"
	"ffuuzz/internal/settings"

	"github.com/gin-gonic/gin"
)

const maskedAPIKey = settings.MaskedAPIKey

// Editor DTOs retain the REST shape while the service owns configuration rules.
type configResponse = settings.View
type configUpdateRequest = settings.Update
type fieldError = config.FieldError

func (s *Server) getConfig(c *gin.Context) {
	view, err := s.settings.Read(c.Request.Context())
	if errors.Is(err, settings.ErrInvalidFile) {
		errorResponse(c, http.StatusUnprocessableEntity, "INVALID_CONFIG_FILE", "configuration file could not be parsed")
		return
	}
	if err != nil {
		s.internalError(c, "CONFIG_READ_FAILED", err)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, view)
}

func (s *Server) updateConfig(c *gin.Context) {
	var req settings.Update
	if !bindJSON(c, &req, false, "INVALID_JSON") {
		return
	}
	if err := s.settings.Save(c.Request.Context(), req); err != nil {
		var validation *settings.ValidationError
		if errors.Is(err, settings.ErrChanged) {
			errorResponse(c, http.StatusConflict, "CONFIG_CHANGED", "Saved configuration changed. Reload it before saving your edits.")
		} else if errors.As(err, &validation) {
			c.JSON(http.StatusBadRequest, errorView{Error: "VALIDATION_FAILED", Message: "Some configuration values are invalid", RequestID: c.GetString("request_id"), Fields: validation.Fields})
		} else {
			s.internalError(c, "CONFIG_WRITE_FAILED", err)
		}
		return
	}
	c.JSON(http.StatusOK, messageView{Message: "Configuration saved. Changes take effect on next restart."})
}

// Runtime values and their provenance are separate from the saved file editor.
func (s *Server) getRuntimeConfig(c *gin.Context) {
	view, err := s.settings.Runtime(c.Request.Context())
	if errors.Is(err, settings.ErrRuntimeUnavailable) {
		errorResponse(c, http.StatusServiceUnavailable, "UNAVAILABLE", "runtime settings are unavailable")
		return
	}
	if err != nil {
		s.internalError(c, "CONFIG_READ_FAILED", err)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, view)
}
