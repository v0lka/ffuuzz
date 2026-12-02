package model

import (
	"time"
)

// Artifact references a stored file containing the full reproduction payload.
type Artifact struct {
	State     string    `json:"state,omitempty" db:"state"`
	ErrorCode string    `json:"error_code,omitempty" db:"error_code"`
	SHA256    string    `json:"sha256,omitempty" db:"sha256"`
	ID        string    `json:"id" db:"id"`
	FindingID string    `json:"finding_id" db:"finding_id"`
	FilePath  string    `json:"file_path" db:"file_path"`
	CreatedAt time.Time `json:"created_at" db:"created_at"`
	SizeBytes int64     `json:"size_bytes" db:"size_bytes"`
}

// ArtifactPayload is the JSON structure written to artifact files
type ArtifactPayload struct {
	RunID                      string              `json:"run_id,omitempty"`
	SchemaVersion              int                 `json:"schema_version"`
	ML                         *MLCriterion        `json:"ml,omitempty"`
	MLScore                    *MLScore            `json:"ml_score,omitempty"`
	SequenceCriterion          *SequenceCriterion  `json:"sequence_criterion,omitempty"`
	Minimization               *MinimizationRecord `json:"minimization,omitempty"`
	FindingID                  string              `json:"finding_id"`
	CampaignID                 string              `json:"campaign_id"`
	Target                     TargetURL           `json:"target"`
	FailureCriterion           FailureCriterion    `json:"failure_criterion"`
	Session                    RecordingSession    `json:"session"`
	MutationSeed               int64               `json:"mutation_seed,string"`
	MutationOps                []string            `json:"mutation_ops,omitempty"`
	MutationTrace              *MutationTrace      `json:"mutation_trace,omitempty"`
	OperatorsByExchange        [][]string          `json:"operators_by_exchange,omitempty"`
	MatchedExchangeIndex       *int                `json:"matched_exchange_index,omitempty"`
	TimeoutControlSession      *RecordingSession   `json:"timeout_control_session,omitempty"`
	TimeoutExtractionRules     []ExtractionRule    `json:"timeout_extraction_rules,omitempty"`
	ServerErrorControlSession  *RecordingSession   `json:"server_error_control_session,omitempty"`
	ServerErrorExtractionRules []ExtractionRule    `json:"server_error_extraction_rules,omitempty"`
	FormalControlSession       *RecordingSession   `json:"formal_control_session,omitempty"`
	FormalExtractionRules      []ExtractionRule    `json:"formal_extraction_rules,omitempty"`
	FormalAnomalyConfig        *AnomalyConfig      `json:"formal_anomaly_config,omitempty"`
}

// FailureCriterion describes the expected anomaly type for reproduction
type FailureCriterion struct {
	RuleID              string               `json:"rule_id,omitempty"`
	FormalDetails       *FindingDetails      `json:"formal_details,omitempty"`
	Type                FindingType          `json:"type"`
	TimeoutMs           int64                `json:"timeout_ms,omitempty"`
	TimeoutPhase        string               `json:"timeout_phase,omitempty"`
	TimeoutEvidence     *TimeoutEvidence     `json:"timeout_evidence,omitempty"`
	HTTPStatus          int                  `json:"http_status,omitempty"`
	ServerErrorEvidence *ServerErrorEvidence `json:"server_error_evidence,omitempty"`
}
