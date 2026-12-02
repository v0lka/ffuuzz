package model

import (
	"encoding/json"
	"errors"
	"time"
)

// Reports fail explicitly instead of silently exporting a partial campaign.
const MaxReportFindings = 5000
const MaxReportSnapshotBytes = 8 << 20

var ErrReportLimit = errors.New("campaign report exceeds export budget")

// CampaignReportInfo deliberately excludes configuration, credentials and seed bodies.
type CampaignReportInfo struct {
	ActiveRunID   string         `json:"active_run_id,omitempty" db:"active_run_id"`
	ID            string         `json:"id" db:"id"`
	Name          string         `json:"name" db:"name"`
	Status        CampaignStatus `json:"status" db:"status"`
	CreatedAt     time.Time      `json:"created_at" db:"created_at"`
	UpdatedAt     time.Time      `json:"updated_at" db:"updated_at"`
	StartedAt     *time.Time     `json:"started_at,omitempty" db:"started_at"`
	FinishedAt    *time.Time     `json:"finished_at,omitempty" db:"finished_at"`
	TestsDone     int64          `json:"tests_done" db:"tests_done"`
	FindingsTotal int            `json:"recorded_findings_counter" db:"findings_total"`
}

// Database projections contain bounded metadata. Verified content is attached
// separately by operations when the caller explicitly selects an artifact mode.
type CampaignReportFinding struct {
	RunID             string          `json:"run_id,omitempty" db:"run_id"`
	ID                string          `json:"id" db:"id"`
	Type              string          `json:"type" db:"type"`
	Status            string          `json:"status" db:"status"`
	Severity          string          `json:"severity" db:"severity"`
	CreatedAt         time.Time       `json:"created_at" db:"created_at"`
	Method            string          `json:"method" db:"method"`
	Endpoint          string          `json:"endpoint" db:"endpoint"`
	ReproduceStatus   string          `json:"reproduce_status" db:"reproduce_status"`
	ReproduceRuns     int             `json:"reproduce_runs" db:"reproduce_runs"`
	Reproducibility   float64         `json:"reproducibility" db:"reproducibility"`
	Minimized         bool            `json:"minimized" db:"minimized"`
	ArtifactID        string          `json:"artifact_id,omitempty" db:"artifact_id"`
	EvidenceState     string          `json:"evidence_state" db:"evidence_state"`
	MetadataTruncated bool            `json:"metadata_truncated" db:"metadata_truncated"`
	Artifact          *ReportArtifact `json:"artifact,omitempty" db:"-"`
	MLScore           *MLScore        `json:"ml_score,omitempty" db:"-"`
}

// Content is attached only by the operation layer after receipt and file checks.
type ReportArtifact struct {
	State    string             `json:"state"`
	Verified bool               `json:"verified"`
	Redacted bool               `json:"redacted"`
	Content  json.RawMessage    `json:"content,omitempty"`
	Steps    []ReportReplayStep `json:"steps,omitempty"`
}

// Replay steps preserve recorded order without claiming a fresh reproduction.
type ReportReplayStep struct {
	Order    int    `json:"order"`
	Method   string `json:"method"`
	Endpoint string `json:"endpoint"`
	Matched  bool   `json:"matched"`
}

// AsOf identifies a repeatable-read database snapshot, including the latest receipts.
type CampaignReportSnapshot struct {
	Build    *BuildInfo              `json:"build,omitempty"`
	AsOf     time.Time               `json:"as_of"`
	Campaign CampaignReportInfo      `json:"campaign"`
	Findings []CampaignReportFinding `json:"findings"`
}
