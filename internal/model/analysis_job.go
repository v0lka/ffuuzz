package model

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"
)

// AnalysisJob records a fixed finding selection independently of HTTP polling.
type AnalysisJob struct {
	ID              string     `json:"job_id" db:"id"`
	CampaignID      string     `json:"campaign_id" db:"campaign_id"`
	Status          string     `json:"status" db:"status"`
	Mode            string     `json:"mode" db:"mode"`
	RetryOf         string     `json:"retry_of,omitempty" db:"retry_of"`
	ModelRequested  string     `json:"model_requested" db:"model_requested"`
	CreatedAt       time.Time  `json:"created_at" db:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at" db:"updated_at"`
	FinishedAt      *time.Time `json:"finished_at,omitempty" db:"finished_at"`
	DeadlineAt      time.Time  `json:"deadline_at" db:"deadline_at"`
	CancelRequested bool       `json:"cancel_requested" db:"cancel_requested"`
	StopReason      string     `json:"-" db:"stop_reason"`
	ErrorCode       string     `json:"error_code,omitempty" db:"error_code"`
	Total           int        `json:"total" db:"total"`
	Queued          int        `json:"queued" db:"queued"`
	Running         int        `json:"running" db:"running"`
	Succeeded       int        `json:"succeeded" db:"succeeded"`
	Failed          int        `json:"failed" db:"failed"`
	Skipped         int        `json:"skipped" db:"skipped"`
	Cancelled       int        `json:"cancelled" db:"cancelled"`
	Interrupted     int        `json:"interrupted" db:"interrupted"`
}

// Unknown persisted states remain closed to dispatch and cancellation.
func (j AnalysisJob) Terminal() bool { return !JobState(j.Status).Active() }

// CompletionStatus resolves counters while their transaction still holds the
// parent lock. An empty result means more items remain; the first stop wins.
func (j AnalysisJob) CompletionStatus() string {
	if j.Queued > 0 || j.Running > 0 {
		return ""
	}
	switch {
	case j.StopReason != "":
		return j.StopReason
	case j.Interrupted > 0:
		return string(JobInterrupted)
	case j.Cancelled > 0:
		return string(JobCancelled)
	case j.Failed > 0 && j.Succeeded > 0:
		return string(JobPartial)
	case j.Failed > 0:
		return string(JobFailed)
	default:
		return string(JobCompleted)
	}
}

// OutcomeUnknown never claims exactly-once execution across a network boundary.
type AnalysisJobItem struct {
	JobID          string    `json:"job_id" db:"job_id"`
	Ordinal        int       `json:"ordinal" db:"ordinal"`
	FindingID      string    `json:"finding_id" db:"finding_id"`
	Status         string    `json:"status" db:"status"`
	AnalysisID     string    `json:"analysis_id,omitempty" db:"analysis_id"`
	ErrorCode      string    `json:"error_code,omitempty" db:"error_code"`
	OutcomeUnknown bool      `json:"outcome_unknown" db:"outcome_unknown"`
	UpdatedAt      time.Time `json:"updated_at" db:"updated_at"`
}

// CanFinishAs excludes aggregate-only results from individual items.
func (i AnalysisJobItem) CanFinishAs(status string) bool {
	next := JobState(status)
	return next != JobCompleted && next != JobPartial && next.Terminal() &&
		JobState(i.Status).CanTransitionTo(next)
}

type AnalysisBatchInput struct {
	Mode       string   `json:"mode"`
	FindingIDs []string `json:"finding_ids,omitempty"`
}

// Fingerprint preserves the on-disk receipt format for the supplied parent spelling.
func (in AnalysisBatchInput) Fingerprint(parent string) string {
	args, _ := json.Marshal(struct {
		Input  AnalysisBatchInput
		Parent string
	}{in, parent})
	sum := sha256.Sum256(args)
	return hex.EncodeToString(sum[:])
}
