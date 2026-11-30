package api

import (
	"context"
	"net/http"
	"time"

	"ffuuzz/internal/model"
	"github.com/gin-gonic/gin"
)

type BaselineReader interface {
	Get(context.Context, string, string) (*model.BaselineSnapshot, error)
	List(context.Context, string, int, int) ([]model.BaselineSnapshot, error)
}

type baselineView struct {
	model.BaselineSnapshot
	Current       bool   `json:"current"`
	CurrentReason string `json:"current_reason,omitempty"`
}

func snapshotView(snapshot model.BaselineSnapshot, campaign *model.Campaign, now time.Time) baselineView {
	view := baselineView{BaselineSnapshot: snapshot, Current: snapshot.Current(now)}
	if !view.Current {
		view.CurrentReason = "quality_unavailable"
		if !now.Before(snapshot.ExpiresAt) {
			view.CurrentReason = "expired"
		}
	}
	if snapshot.ContextHash != campaign.Config.BaselineContextHash() {
		view.Current, view.CurrentReason = false, "configuration_changed"
	}
	if snapshot.RecordingID != "" {
		found := false
		for _, id := range campaign.RecordingIDs {
			found = found || id == snapshot.RecordingID
		}
		if !found {
			view.Current, view.CurrentReason = false, "recording_removed"
		}
	}
	return view
}

func (s *Server) baselineCampaign(c *gin.Context) (*model.Campaign, bool) {
	id, ok := requireUUIDParam(c, "id")
	if !ok {
		return nil, false
	}
	campaign := s.requireCampaign(c, c.Request.Context(), id, "GET_FAILED")
	if campaign == nil {
		return nil, false
	}
	if s.baselines == nil {
		errorResponse(c, http.StatusServiceUnavailable, "BASELINES_UNAVAILABLE", "baseline storage unavailable")
		return nil, false
	}
	return campaign, true
}

func (s *Server) getCampaignBaselines(c *gin.Context) {
	campaign, ok := s.baselineCampaign(c)
	if !ok {
		return
	}
	limit, offset, ok := s.parsePagination(c)
	if !ok {
		return
	}
	snapshots, err := s.baselines.List(c.Request.Context(), campaign.ID, limit, offset)
	if err != nil {
		s.internalError(c, "BASELINES_FAILED", err)
		return
	}
	if len(snapshots) == 0 {
		c.Status(http.StatusNoContent)
		return
	}
	views := make([]baselineView, 0, len(snapshots))
	now := time.Now()
	for _, snapshot := range snapshots {
		views = append(views, snapshotView(snapshot, campaign, now))
	}
	c.JSON(http.StatusOK, views)
}

func (s *Server) getCampaignBaseline(c *gin.Context) {
	key := c.Param("key")
	if !model.BaselineHashValid(key) {
		errorResponse(c, http.StatusBadRequest, "INVALID_BASELINE_KEY", "baseline key must be a SHA-256 digest")
		return
	}
	campaign, ok := s.baselineCampaign(c)
	if !ok {
		return
	}
	snapshot, err := s.baselines.Get(c.Request.Context(), campaign.ID, key)
	if err != nil {
		s.internalError(c, "BASELINE_FAILED", err)
		return
	}
	if snapshot == nil {
		errorResponse(c, http.StatusNotFound, "NOT_FOUND", "baseline not found")
		return
	}
	c.JSON(http.StatusOK, snapshotView(*snapshot, campaign, time.Now()))
}
