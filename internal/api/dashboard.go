package api

import (
	"context"
	"net/http"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"

	"github.com/gin-gonic/gin"
)

type summaryCounter interface {
	Count(context.Context) (int64, error)
}
type campaignSummaryCounter interface {
	Count(context.Context, string) (int64, error)
}

// Optional precomputed counts declare their snapshot time in the same response.
type DashboardSummaryReader interface {
	DashboardSummary(context.Context) (*model.DashboardSummary, error)
}

func (s *Server) dashboardSummary(c *gin.Context) {
	if s.dashboard != nil {
		ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
		defer cancel()
		summary, err := s.dashboard.DashboardSummary(ctx)
		if err != nil || summary == nil || summary.AsOf.IsZero() {
			errorResponse(c, http.StatusServiceUnavailable, "SUMMARY_UNAVAILABLE", "summary snapshot is unavailable")
			return
		}
		c.Header("Cache-Control", "no-store")
		c.JSON(http.StatusOK, dashboardView{Recordings: summary.Recordings, Campaigns: summary.Campaigns,
			ActiveCampaigns: summary.ActiveCampaigns, Findings: summary.Findings, AsOf: &summary.AsOf, Source: summary.Source})
		return
	}
	recordings, campaigns, findings := s.recordingCounts, s.campaignCounts, s.findingCounts
	if recordings == nil || campaigns == nil || findings == nil {
		errorResponse(c, http.StatusServiceUnavailable, "SUMMARY_UNAVAILABLE", "summary counters are unavailable")
		return
	}
	ctx := c.Request.Context()
	result := dashboardView{}
	for _, item := range []struct {
		value *int64
		count func() (int64, error)
	}{
		{&result.Recordings, func() (int64, error) { return recordings.Count(ctx) }},
		{&result.Campaigns, func() (int64, error) { return campaigns.Count(ctx, "") }},
		{&result.ActiveCampaigns, func() (int64, error) { return campaigns.Count(ctx, "RUNNING") }},
		{&result.Findings, func() (int64, error) { return findings.Count(ctx) }},
	} {
		count, err := item.count()
		if err != nil {
			s.internalError(c, "SUMMARY_FAILED", err)
			return
		}
		*item.value = count
	}
	c.JSON(http.StatusOK, result)
}

type analysisSummaryCounter interface {
	CountAnalysis(context.Context, string) (int64, int64, error)
}

func (s *Server) campaignAnalysisProgress(c *gin.Context) {
	id, ok := requireUUIDParam(c, "id")
	if !ok {
		return
	}
	if s.requireCampaign(c, c.Request.Context(), id, "GET_FAILED") == nil {
		return
	}
	counter := s.analysisCounts
	if counter == nil {
		errorResponse(c, http.StatusServiceUnavailable, "SUMMARY_UNAVAILABLE", "analysis counters are unavailable")
		return
	}
	analyzed, total, err := counter.CountAnalysis(c.Request.Context(), id)
	if err != nil {
		s.internalError(c, "SUMMARY_FAILED", err)
		return
	}
	// Legacy aggregate counts cannot declare a particular batch successful.
	jobs, jobErr := s.analysisOps.BatchJobs(c.Request.Context(), id, 1, 0)
	if jobErr != nil && operations.PublicError(jobErr).Code != "UNAVAILABLE" {
		s.operationError(c, jobErr)
		return
	}
	var current *model.AnalysisJob
	if len(jobs) > 0 {
		current = &jobs[0]
	}
	c.JSON(http.StatusOK, analysisProgressView{Analyzed: analyzed, Total: total, Running: current != nil && !current.Terminal(), Job: current})
}
