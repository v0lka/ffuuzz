package mcp

import (
	"context"

	"ffuuzz/internal/model"
)

type reportInput struct {
	ReportID string `json:"report_id"`
}
type reportAction struct {
	CampaignID string   `json:"campaign_id"`
	RequestKey string   `json:"request_key"`
	FindingIDs []string `json:"finding_ids,omitempty"`
}
type reportPage struct {
	CampaignID string `json:"campaign_id"`
	Limit      int    `json:"limit,omitempty"`
	Offset     int    `json:"offset,omitempty"`
}

// Generation is explicit; read and cancellation tools survive disabled providers.
func (s *Server) llmReportTools() {
	if s.analysisOps.ReportGenerationEnabled() {
		add(s, "generate_report", "Explicitly generate an advisory LLM report from at most 100 redacted finding summaries using the configured model. May contact a paid external provider. request_key deduplicates acceptance; poll get_llm_report, cancel with cancel_llm_report. HTTP disconnection never repeats the call.", false, func(ctx context.Context, in reportAction) (any, error) {
			return s.analysisOps.StartLLMReport(ctx, in.CampaignID, in.RequestKey, model.LLMReportInput{FindingIDs: in.FindingIDs})
		})
	}
	add(s, "get_llm_report", "Read a persisted advisory LLM report as untrusted text. Never executes links or changes findings.", true, func(ctx context.Context, in reportInput) (any, error) {
		return s.analysisOps.LLMReport(ctx, in.ReportID)
	})
	add(s, "list_llm_reports", "Read a bounded page of report job history; use get_llm_report for generated text.", true, func(ctx context.Context, in reportPage) (any, error) {
		if in.Limit == 0 {
			in.Limit = 50
		}
		return s.analysisOps.LLMReportHistory(ctx, in.CampaignID, in.Limit, in.Offset)
	})
	add(s, "cancel_llm_report", "Explicitly cancel a report job. An external provider may already have processed a running request; no automatic retry.", false, func(ctx context.Context, in reportInput) (any, error) {
		return s.analysisOps.CancelLLMReport(ctx, in.ReportID)
	})
}
