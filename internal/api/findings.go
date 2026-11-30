package api

import (
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
)

func (s *Server) listFindings(c *gin.Context) {
	limit, offset, ok := s.parsePagination(c)
	if !ok {
		return
	}
	s.respondFindings(c, c.Query("campaign_id"), limit, offset)
}

func (s *Server) respondFindings(c *gin.Context, campaignID string, limit, offset int) {
	findings, err := s.findingOps.QueryFindings(c.Request.Context(), operations.FindingFilter{
		CampaignID: campaignID, Type: c.Query("type"), Status: c.Query("status"),
		Severity: c.Query("severity"), ReviewLabel: c.Query("review_label"), ReviewPriority: c.Query("review_priority"),
		Since: c.Query("since"), Limit: limit, Offset: offset,
	})
	if err != nil {
		s.operationStoreError(c, "LIST_FAILED", err)
		return
	}
	listResponse(c, findings)
}

func (s *Server) getFinding(c *gin.Context) {
	id, ok := requireUUIDParam(c, "id")
	if !ok {
		return
	}

	finding, err := s.findingOps.Finding(c.Request.Context(), id)
	if err != nil {
		s.operationStoreError(c, "GET_FAILED", err)
		return
	}

	c.JSON(http.StatusOK, finding)
}

func (s *Server) getFindingArtifact(c *gin.Context) {
	id, ok := requireUUIDParam(c, "id")
	if !ok {
		return
	}

	data, err := s.findingOps.FindingArtifactData(c.Request.Context(), id)
	if err != nil {
		if operations.PublicError(err).Code == "ARTIFACT_UNAVAILABLE" {
			// Metadata exists: preserve the local REST read-failure contract.
			errorResponse(c, http.StatusInternalServerError, "READ_FAILED", "artifact unavailable")
			return
		}
		s.operationError(c, err)
		return
	}

	c.Data(http.StatusOK, "application/json", data)
}

type reproduceRequest struct {
	Runs int `json:"runs"`
}

func (s *Server) reproduceFinding(c *gin.Context) {
	id, ok := requireUUIDParam(c, "id")
	if !ok {
		return
	}

	req := &reproduceRequest{Runs: 3}
	if !bindJSON(c, &req, true, "INVALID_BODY") {
		return
	}
	if req == nil {
		errorResponse(c, http.StatusBadRequest, "INVALID_BODY", "a reproduction JSON object is required")
		return
	}

	if _, err := s.findingOps.Reproduce(c.Request.Context(), id, req.Runs); err != nil {
		s.operationError(c, err)
		return
	}
	c.JSON(http.StatusAccepted, reproductionAcceptedView{FindingID: id, ReproduceStatus: string(model.ReproduceEnqueued), Runs: req.Runs, EnqueuedAt: time.Now().UTC().Truncate(time.Second)})
}
