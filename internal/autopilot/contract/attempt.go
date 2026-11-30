package contract

import (
	"context"
	"time"
)

const (
	MaxAttemptResultBytes         = 24 << 10
	MaxAttemptRecordBytes         = 32 << 10
	MaxTaskAttempts               = 32
	MaxAttemptArtifactBytes int64 = 4 << 20
)

type AttemptState string

const (
	AttemptReserved    AttemptState = "reserved"
	AttemptRunning     AttemptState = "running"
	AttemptUnknown     AttemptState = "unknown"
	AttemptCompleted   AttemptState = "completed"
	AttemptFailed      AttemptState = "failed"
	AttemptCancelled   AttemptState = "cancelled"
	AttemptInterrupted AttemptState = "interrupted"
)

func (s AttemptState) Terminal() bool {
	return s == AttemptCompleted || s == AttemptFailed || s == AttemptCancelled || s == AttemptInterrupted
}

// AttemptOwner is fixed at admission. Epoch/claim fence later bookkeeping and
// never replace this identity or grant another role access to the record.
type AttemptOwner struct {
	TaskID       string `json:"task_id"`
	PlanVersion  int64  `json:"plan_version"`
	StepID       string `json:"step_id"`
	DelegationID string `json:"delegation_id"`
	ActionID     string `json:"action_id"`
	RequestKey   string `json:"request_key"`
}

// AttemptSource pins the safe 8.1 snapshot and its exact selected occurrence.
// Artifact provenance may describe an older run and is preserved separately.
type AttemptSource struct {
	SnapshotID      string `json:"snapshot_id"`
	SnapshotSHA256  string `json:"snapshot_sha256"`
	EvidenceID      string `json:"evidence_id"`
	FindingID       string `json:"finding_id"`
	CampaignID      string `json:"campaign_id"`
	OccurrenceRunID string `json:"occurrence_run_id"`
	ArtifactID      string `json:"artifact_id"`
	ArtifactRunID   string `json:"artifact_run_id"`
	ArtifactSHA256  string `json:"artifact_sha256"`
	// Zero is retained only for legacy history and is never inferred from live data.
	ArtifactSizeBytes int64 `json:"artifact_size_bytes,omitempty"`
}

// AttemptResult contains bounded measurements, never HTTP bytes or raw errors.
// Execution state, detector verdict and completion reason are distinct facts.
type AttemptResult struct {
	Verdict          string          `json:"verdict"`
	CompletionReason string          `json:"completion_reason"`
	DetectorReason   string          `json:"detector_reason,omitempty"`
	ErrorCode        string          `json:"error_code,omitempty"`
	Runs             int             `json:"runs"`
	CompletedRuns    int             `json:"completed_runs"`
	MatchedRuns      int             `json:"matched_runs"`
	HealthyControls  int             `json:"healthy_controls"`
	Samples          []AttemptSample `json:"samples,omitempty"`
}

type AttemptSample struct {
	Run        int    `json:"run"`
	Role       string `json:"role"`
	Outcome    string `json:"outcome"`
	HTTPStatus int    `json:"http_status,omitempty"`
	ObservedMs int64  `json:"observed_ms"`
	BodySHA256 string `json:"body_sha256,omitempty"`
	Matched    *bool  `json:"matched,omitempty"`
}

type ReproductionAttempt struct {
	ID              string        `json:"id"`
	Owner           AttemptOwner  `json:"owner"`
	Source          AttemptSource `json:"source"`
	Runs            int           `json:"runs"`
	Epoch           string        `json:"epoch"`
	ClaimID         string        `json:"claim_id,omitempty"`
	State           AttemptState  `json:"state"`
	CancelRequested bool          `json:"cancel_requested"`
	Result          AttemptResult `json:"result"`
	CreatedAt       time.Time     `json:"created_at"`
	StartedAt       time.Time     `json:"started_at,omitempty"`
	FinishedAt      time.Time     `json:"finished_at,omitempty"`
}

// AttemptWrite commits the bounded ledger and the exact task action/resource
// links in one transaction. No method dispatches HTTP or enters a worker queue.
type AttemptWrite struct {
	Write           Write
	Attempt         ReproductionAttempt
	ExpectedState   AttemptState
	ExpectedClaimID string
	Create          bool
}

type AttemptStore interface {
	SaveAttempt(context.Context, AttemptWrite) (Receipt, error)
	GetAttempt(context.Context, string, string) (*ReproductionAttempt, error)
	ListAttempts(context.Context, string, int, int) ([]ReproductionAttempt, error)
}
