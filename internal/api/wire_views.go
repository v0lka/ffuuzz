package api

import (
	"time"

	"ffuuzz/internal/config"
	"ffuuzz/internal/model"
	"ffuuzz/internal/mutate"
)

// Named envelopes keep handler output and generated JSON schemas in agreement.
type errorView struct {
	Error     string              `json:"error"`
	Message   string              `json:"message"`
	RequestID string              `json:"request_id"`
	Fields    []config.FieldError `json:"fields,omitempty"`
}
type messageView struct {
	Message string `json:"message"`
}
type addedRecordingsView struct {
	Added int `json:"added"`
}
type deletedRecordingsView struct {
	Deleted int64 `json:"deleted"`
}
type reproductionAcceptedView struct {
	FindingID       string    `json:"finding_id"`
	ReproduceStatus string    `json:"reproduce_status"`
	Runs            int       `json:"runs"`
	EnqueuedAt      time.Time `json:"enqueued_at"`
}
type visualizationView struct {
	CampaignID    string                       `json:"campaign_id"`
	Status        model.CampaignStatus         `json:"status"`
	Visualization *model.CampaignVisualization `json:"visualization"`
}
type timelineView struct {
	CampaignID string                      `json:"campaign_id"`
	Items      []model.FindingTimelineItem `json:"items"`
	Limit      int                         `json:"limit"`
	Offset     int                         `json:"offset"`
}
type analysisProgressView struct {
	Analyzed int64              `json:"analyzed"`
	Total    int64              `json:"total"`
	Running  bool               `json:"running"`
	Job      *model.AnalysisJob `json:"job"`
}
type llmBackendsView struct {
	Backends []model.LLMBackendInfo `json:"backends"`
}
type mutationCatalogView struct {
	Categories []mutate.OperatorCategory `json:"categories"`
}

// Live counters need no snapshot timestamp; materialized summaries provide it.
type dashboardView struct {
	Recordings      int64      `json:"recordings"`
	Campaigns       int64      `json:"campaigns"`
	ActiveCampaigns int64      `json:"active_campaigns"`
	Findings        int64      `json:"findings"`
	AsOf            *time.Time `json:"as_of,omitempty"`
	Source          string     `json:"source,omitempty"`
}
