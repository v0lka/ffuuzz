package api

import (
	"context"
	"net/http"
	"strings"
	"time"
	"unicode"

	"ffuuzz/internal/model"
	"github.com/gin-gonic/gin"
)

// Timeline readers project metadata in SQL instead of loading payload-bearing findings.
type findingTimelineReader interface {
	ListTimeline(context.Context, string, int, int) ([]model.FindingTimelineItem, error)
}

func (s *Server) getCampaignVisualization(c *gin.Context) {
	id, ok := requireUUIDParam(c, "id")
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()
	campaign := s.requireCampaign(c, ctx, id, "VISUALIZATION_FAILED")
	if campaign == nil {
		return
	}
	// Missing legacy history is explicit; seed responses cannot reconstruct live data.
	visual := campaign.Execution.Visualization
	if visual == nil {
		visual = &model.CampaignVisualization{Version: 1}
	}
	c.JSON(http.StatusOK, visualizationView{CampaignID: id, Status: campaign.Status, Visualization: visual})
}

func (s *Server) campaignTimeline(c *gin.Context) {
	id, ok := requireUUIDParam(c, "id")
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()
	campaign := s.requireCampaign(c, ctx, id, "TIMELINE_FAILED")
	if campaign == nil {
		return
	}
	reader := s.findingTimeline
	if reader == nil {
		errorResponse(c, http.StatusServiceUnavailable, "TIMELINE_UNAVAILABLE", "finding timeline is unavailable")
		return
	}
	limit, offset, ok := s.parsePagination(c)
	if !ok {
		return
	}
	items, err := reader.ListTimeline(ctx, id, limit, offset)
	if err != nil {
		s.internalError(c, "TIMELINE_FAILED", err)
		return
	}
	if items == nil {
		items = []model.FindingTimelineItem{}
	}
	// Cap even alternate store implementations before returning transport metadata.
	if len(items) > limit {
		items = items[:limit]
	}
	for i := range items {
		items[i].Method = visualizationText(items[i].Method, 32)
		items[i].Endpoint = visualizationText(strings.SplitN(strings.SplitN(items[i].Endpoint, "?", 2)[0], "#", 2)[0], 512)
		items[i].MutationType = visualizationText(items[i].MutationType, 128)
	}
	c.JSON(http.StatusOK, timelineView{CampaignID: id, Items: items, Limit: limit, Offset: offset})
}

func visualizationText(value string, maxBytes int) string {
	value = strings.ToValidUTF8(value, "�")
	value = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, value)
	if len(value) > maxBytes {
		value = strings.ToValidUTF8(value[:maxBytes], "")
	}
	return value
}
