package api

import (
	"errors"
	"net/http"

	"ffuuzz/internal/localmodel"
	"github.com/gin-gonic/gin"
)

// The transport retains application capabilities, not a process or filesystem.
type LocalModelService interface {
	Status() localmodel.Status
	Setup(localmodel.SetupRequest) (localmodel.Status, error)
	Cancel()
	Unload() error
}

// Both reviewed profiles share the same setup and lifecycle contract.
func (s *Server) requestedLocalModel(c *gin.Context) LocalModelService {
	var manager LocalModelService
	switch c.Query("purpose") {
	case "", "chat":
		manager = s.localModel
	case "embeddings":
		manager = s.embeddingModel
	default:
		errorResponse(c, 400, "INVALID_MODEL_PURPOSE", "Choose chat or embeddings")
		return nil
	}
	if manager == nil {
		errorResponse(c, 503, "UNAVAILABLE", "Local model management is unavailable")
	}
	return manager
}

func (s *Server) localModelStatus(c *gin.Context) {
	manager := s.requestedLocalModel(c)
	if manager == nil {
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, manager.Status())
}

func (s *Server) prepareLocalModel(c *gin.Context) {
	manager := s.requestedLocalModel(c)
	if manager == nil {
		return
	}
	var req localmodel.SetupRequest
	if !bindJSON(c, &req, false, "INVALID_JSON") {
		return
	}
	status, err := manager.Setup(req)
	if err != nil {
		switch {
		case errors.Is(err, localmodel.ErrBusy):
			errorResponse(c, 409, "LOCAL_MODEL_BUSY", "Finish current model work or unload the engine before preparing another file")
		case errors.Is(err, localmodel.ErrUnsupported):
			errorResponse(c, 400, "UNSUPPORTED_PLATFORM", err.Error())
		default:
			errorResponse(c, 400, "INVALID_MODEL", "Choose a reviewed model and exactly one source: download or an existing server-side file")
		}
		return
	}
	c.JSON(http.StatusAccepted, status)
}

func (s *Server) cancelLocalModel(c *gin.Context) {
	manager := s.requestedLocalModel(c)
	if manager == nil {
		return
	}
	manager.Cancel()
	c.JSON(http.StatusOK, manager.Status())
}

func (s *Server) unloadLocalModel(c *gin.Context) {
	manager := s.requestedLocalModel(c)
	if manager == nil {
		return
	}
	if err := manager.Unload(); err != nil {
		errorResponse(c, 409, "LOCAL_MODEL_BUSY", "The model is in use; stop active work before unloading")
		return
	}
	c.JSON(http.StatusOK, manager.Status())
}
