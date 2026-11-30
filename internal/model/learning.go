package model

import (
	"encoding/json"
	"errors"
	"time"
)

var ErrReviewConflict = errors.New("review revision conflict")

// FindingReviewSummary is a read-only projection of the latest review revision.
// No review is represented by an absent summary, independently of an unknown label.
type FindingReviewSummary struct {
	Revision int    `json:"revision"`
	Label    string `json:"label"`
	Priority *int   `json:"priority,omitempty"`
}

// Features contain observations only: no human label, severity or model output.
type FindingFeatures struct {
	SchemaVersion int            `json:"schema_version"`
	InputSHA256   string         `json:"input_sha256"`
	Values        map[string]any `json:"values"`
	Missing       []string       `json:"missing"`
}

type FindingReview struct {
	ID          string           `json:"id"`
	FindingID   string           `json:"finding_id"`
	Revision    int              `json:"revision"`
	Label       string           `json:"label"`
	Priority    *int             `json:"priority,omitempty"`
	Reviewer    string           `json:"reviewer"`
	Reason      string           `json:"reason"`
	CreatedAt   time.Time        `json:"created_at"`
	InputSHA256 string           `json:"input_sha256,omitempty"`
	GroupSHA256 string           `json:"group_sha256,omitempty"`
	Features    *FindingFeatures `json:"features,omitempty"`
}

type DatasetExample struct {
	SchemaVersion        int            `json:"schema_version"`
	FeatureSchemaVersion int            `json:"feature_schema_version"`
	FindingID            string         `json:"finding_id"`
	Label                string         `json:"label"`
	Priority             *int           `json:"priority,omitempty"`
	ReviewRevision       int            `json:"review_revision"`
	Split                string         `json:"split"`
	GroupSHA256          string         `json:"group_sha256"`
	InputSHA256          string         `json:"input_sha256"`
	Features             map[string]any `json:"features"`
	Missing              []string       `json:"missing"`
}

type AnalysisRun struct {
	BatchJobID            string       `json:"batch_job_id,omitempty"`
	BatchOrdinal          int          `json:"batch_ordinal,omitempty"`
	ID                    string       `json:"id"`
	FindingID             string       `json:"finding_id"`
	Status                string       `json:"status"`
	StartedAt             time.Time    `json:"started_at"`
	CompletedAt           *time.Time   `json:"completed_at,omitempty"`
	EvidenceSchemaVersion int          `json:"evidence_schema_version"`
	InputSHA256           string       `json:"input_sha256"`
	PromptVersion         string       `json:"prompt_version"`
	ModelRequested        string       `json:"model_requested"`
	ModelUsed             string       `json:"model_used,omitempty"`
	ErrorCode             string       `json:"error_code,omitempty"`
	Analysis              *LLMAnalysis `json:"analysis,omitempty"`
	// Snapshot is a bounded safe input, retained privately for reproducibility.
	Input json.RawMessage `json:"input,omitempty"`
}

// BatchResult preserves successful effects even when cancellation was requested.
// Failed network calls may have an unknown external outcome.
func (r AnalysisRun) BatchResult(stop string) (status string, unknown bool) {
	if r.Status == string(JobSucceeded) {
		return string(JobSucceeded), false
	}
	unknown = r.ErrorCode == "CANCELED" || r.ErrorCode == "TIMEOUT" || r.ErrorCode == "OPERATION_FAILED"
	if stop != "" {
		return stop, unknown
	}
	if r.ErrorCode == "CANCELED" {
		return string(JobInterrupted), unknown
	}
	return string(JobFailed), unknown
}
