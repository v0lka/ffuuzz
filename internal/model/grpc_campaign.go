package model

import (
	"encoding/json"
	"time"
)

// Protocol-specific records preserve exact unframed messages for later replay.
type GRPCRecording struct {
	ID            string       `json:"id"`
	CreatedAt     time.Time    `json:"created_at"`
	TargetURL     string       `json:"target_url"`
	Exchange      GRPCExchange `json:"exchange"`
	Incomplete    bool         `json:"incomplete"`
	RequestCount  int          `json:"request_count"`
	ResponseCount int          `json:"response_count"`
	RequestBytes  int          `json:"request_bytes"`
	ResponseBytes int          `json:"response_bytes"`
}

// Inline credentials remain in memory; persisted campaigns contain summaries only.
type GRPCCampaignInput struct {
	Request     GRPCReplayInput `json:"request"`
	RecordingID string          `json:"recording_id,omitempty"`
	MaxTests    int             `json:"max_tests,omitempty"`
	MaxRPCs     int             `json:"max_rpcs,omitempty"`
	DurationSec int             `json:"duration_sec,omitempty"`
	RPS         int             `json:"rps,omitempty"`
	ConfirmRuns int             `json:"confirm_runs,omitempty"`
	Seed        int64           `json:"seed,omitempty"`
	Operators   []string        `json:"operators,omitempty"`
}

// Campaign counters include baseline, candidate and confirmation RPCs.
type GRPCCampaign struct {
	ID        string    `json:"id"`
	SchemaID  string    `json:"schema_id"`
	Method    string    `json:"method"`
	Status    string    `json:"status"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	// Historical campaigns may lack a manifest; missing inputs are never guessed.
	Run              *GRPCRunManifest    `json:"run,omitempty"`
	StartedAt        *time.Time          `json:"started_at,omitempty"`
	FinishedAt       *time.Time          `json:"finished_at,omitempty"`
	CompletionReason RunCompletionReason `json:"completion_reason,omitempty"`
	Tests            int                 `json:"tests"`
	CallsIssued      int                 `json:"calls_issued"`
	MaxRPCs          int                 `json:"max_rpcs"`
	Findings         int                 `json:"findings"`
	Stats            GRPCReplayStats     `json:"stats"`
	ErrorCode        string              `json:"error_code,omitempty"`
}

// Criteria describe reproducible protocol differences, not proven exploitation.
type GRPCCriterion struct {
	Kind        string `json:"kind"`
	StatusCode  int32  `json:"status_code,omitempty"`
	MetadataKey string `json:"metadata_key,omitempty"`
	ValueDigest string `json:"value_digest,omitempty"`
}
type GRPCFinding struct {
	ID                string          `json:"id"`
	CampaignID        string          `json:"campaign_id"`
	SchemaID          string          `json:"schema_id"`
	Method            string          `json:"method"`
	CreatedAt         time.Time       `json:"created_at"`
	Criterion         GRPCCriterion   `json:"criterion"`
	Operator          string          `json:"operator"`
	Field             string          `json:"field,omitempty"`
	Confirmed         bool            `json:"confirmed"`
	Runs              int             `json:"runs"`
	Matched           int             `json:"matched"`
	Reproduced        *bool           `json:"reproduced,omitempty"`
	ReproductionStats GRPCReplayStats `json:"reproduction_stats"`
	ReproductionCalls int             `json:"reproduction_calls"`
	// The internal history version is independent of the number of target calls.
	ReproductionRevision int64           `json:"reproduction_revision,omitempty"`
	Control              GRPCReplayInput `json:"control"`
	Candidate            GRPCReplayInput `json:"candidate"`
	Evidence             GRPCExchange    `json:"evidence"`
	EvidenceTruncated    bool            `json:"evidence_truncated"`
}

// A bounded object store keeps native gRPC history separate from HTTP JSONB.
type GRPCObject struct {
	ID        string          `db:"id"`
	Kind      string          `db:"kind"`
	ParentID  string          `db:"parent_id"`
	Status    string          `db:"status"`
	Data      json.RawMessage `db:"data"`
	CreatedAt time.Time       `db:"created_at"`
}
