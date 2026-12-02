package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"ffuuzz/internal/controlapi"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
)

type createCampaignRequest struct {
	Name         string               `json:"name" binding:"required"`
	RecordingIDs []string             `json:"recording_ids" binding:"required"`
	Config       model.CampaignConfig `json:"config" binding:"required"`
}

func (s *Server) createCampaign(c *gin.Context) {
	var req createCampaignRequest
	if !bindJSON(c, &req, false, "INVALID_BODY") {
		return
	}

	key, ok := operationRequestKey(c)
	if !ok {
		return
	}
	result, err := s.campaignCommands.SubmitCampaignCreate(c.Request.Context(), operations.CreateCampaignAction{RequestKey: key, Name: req.Name, RecordingIDs: req.RecordingIDs, Config: req.Config})
	s.operationAcceptanceResponse(c, result, err)
}

func (s *Server) startCampaign(c *gin.Context) {
	s.submitCampaignCommand(c, s.campaignCommands.SubmitCampaignStart, true)
}

func (s *Server) stopCampaign(c *gin.Context) {
	s.submitCampaignCommand(c, s.campaignCommands.SubmitCampaignStop, false)
}

// The receipt acknowledges acceptance; campaign state is observed separately.
func (s *Server) submitCampaignCommand(c *gin.Context, submit func(context.Context, operations.CampaignAction) (*operations.Operation, error), keyRequired bool) {
	id, ok := requireUUIDParam(c, "id")
	if !ok {
		return
	}
	key := ""
	// New Stop needs only run_id; optional legacy headers retain syntax checks.
	if keyRequired || len(c.Request.Header.Values("Idempotency-Key")) > 0 {
		var ok bool
		key, ok = operationRequestKey(c)
		if !ok {
			return
		}
	}
	// Reject ambiguous query values before the shared UUID validation.
	values := c.Request.URL.Query()["run_id"]
	if len(values) > 1 {
		errorResponse(c, http.StatusBadRequest, "INVALID_ID", "one run_id query value is required")
		return
	}
	result, err := submit(c.Request.Context(), operations.CampaignAction{CampaignID: id, RequestKey: key, RunID: c.Query("run_id")})
	s.operationAcceptanceResponse(c, result, err)
}

// Keyed commands use one explicit key; duplicate header fields are ambiguous.
func operationRequestKey(c *gin.Context) (string, bool) {
	values := c.Request.Header.Values("Idempotency-Key")
	if len(values) != 1 || len(values[0]) == 0 || len(values[0]) > 128 {
		errorResponse(c, http.StatusBadRequest, "INVALID_REQUEST_KEY", "one Idempotency-Key header containing 1–128 bytes is required")
		return "", false
	}
	return values[0], true
}

func (s *Server) operationAcceptanceResponse(c *gin.Context, result *operations.Operation, err error) {
	if err == nil && result != nil {
		c.Header("Location", "/api/v1/operations/"+result.ID)
	}
	s.privateOperationResponse(c, http.StatusAccepted, result, err)
}

func (s *Server) listCampaigns(c *gin.Context) {
	limit, offset, ok := s.parsePagination(c)
	if !ok {
		return
	}
	status := c.Query("status")
	if status != "" && !model.CampaignStatus(status).Valid() {
		errorResponse(c, http.StatusBadRequest, "INVALID_STATUS", "status must be one of: CREATED, STARTING, RUNNING, STOPPING, STOPPED, FINISHED, FAILED")
		return
	}

	campaigns, err := s.campaignCatalog.List(c.Request.Context(), status, limit, offset)
	if err != nil {
		s.internalError(c, "LIST_FAILED", err)
		return
	}

	views := make([]controlapi.CampaignView, 0, len(campaigns))
	for i := range campaigns {
		views = append(views, *controlapi.Campaign(&campaigns[i]))
	}
	listResponse(c, views)
}

func (s *Server) getCampaign(c *gin.Context) {
	id, ok := requireUUIDParam(c, "id")
	if !ok {
		return
	}

	campaign := s.requireCampaign(c, c.Request.Context(), id, "GET_FAILED")
	if campaign == nil {
		return
	}

	c.JSON(http.StatusOK, controlapi.Campaign(campaign))
}

func (s *Server) getCampaignStats(c *gin.Context) {
	id, ok := requireUUIDParam(c, "id")
	if !ok {
		return
	}

	stats, err := s.buildCampaignStats(c.Request.Context(), id)
	if err != nil {
		s.operationStoreError(c, "STATS_FAILED", err)
		return
	}
	if stats == nil {
		errorResponse(c, http.StatusNotFound, "NOT_FOUND", "campaign not found")
		return
	}

	c.JSON(http.StatusOK, stats)
}

// Preserve the REST missing-campaign contract around shared application statistics.
func (s *Server) buildCampaignStats(ctx context.Context, id string) (*model.CampaignStats, error) {
	result, err := s.campaignQueries.CampaignStatistics(ctx, id)
	var public *operations.Error
	if errors.As(err, &public) && public.Code == "NOT_FOUND" {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return result, nil
}

func (s *Server) getCampaignFindings(c *gin.Context) {
	id, ok := requireUUIDParam(c, "id")
	if !ok {
		return
	}

	campaign := s.requireCampaign(c, c.Request.Context(), id, "GET_FAILED")
	if campaign == nil {
		return
	}

	limit, offset, ok := s.parsePagination(c)
	if !ok {
		return
	}
	s.respondFindings(c, id, limit, offset)
}

type addRecordingsRequest struct {
	Scheme     string `json:"scheme" binding:"required"`
	Host       string `json:"host" binding:"required"`
	Port       int    `json:"port" binding:"required"`
	PathPrefix string `json:"path_prefix"`
}

func (s *Server) addRecordingsToCampaign(c *gin.Context) {
	id, ok := requireUUIDParam(c, "id")
	if !ok {
		return
	}

	var req addRecordingsRequest
	if !bindJSON(c, &req, false, "INVALID_BODY") {
		return
	}

	added, err := s.campaignCommands.AddCampaignRecordings(c.Request.Context(), id, operations.CampaignRecordingFilter{
		Scheme: req.Scheme, Host: req.Host, Port: req.Port, PathPrefix: req.PathPrefix,
	})
	s.operationResponse(c, http.StatusOK, addedRecordingsView{Added: added}, err)
}

type editCampaignRequest = operations.EditCampaignInput

func (s *Server) editCampaign(c *gin.Context) {
	id, ok := requireUUIDParam(c, "id")
	if !ok {
		return
	}

	var req editCampaignRequest
	if !bindJSON(c, &req, false, "INVALID_BODY") {
		return
	}

	campaign, err := s.campaignCommands.EditCampaign(c.Request.Context(), id, req)
	if err != nil {
		s.operationError(c, err)
		return
	}
	view, err := controlapi.CampaignEdit(campaign, req.Config != nil)
	s.operationResponse(c, http.StatusOK, view, err)
}

type quickCreateCampaignRequest struct {
	Name   string               `json:"name" binding:"required"`
	Filter addRecordingsRequest `json:"filter" binding:"required"`
}

func (s *Server) quickCreateCampaign(c *gin.Context) {
	var req quickCreateCampaignRequest
	if !bindJSON(c, &req, false, "INVALID_BODY") {
		return
	}

	key, ok := operationRequestKey(c)
	if !ok {
		return
	}
	result, err := s.campaignCommands.SubmitQuickCampaignCreate(c.Request.Context(), operations.QuickCreateCampaignAction{
		RequestKey: key, Name: req.Name,
		Filter: operations.CampaignRecordingFilter{Scheme: req.Filter.Scheme, Host: req.Filter.Host, Port: req.Filter.Port, PathPrefix: req.Filter.PathPrefix},
	})
	s.operationAcceptanceResponse(c, result, err)
}
