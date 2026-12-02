package contract

import (
	"encoding/json"
	"time"
)

const (
	MaxReportFindings      = 10000
	MaxReportEvidenceBytes = 256 << 10
	MaxTaskReportBytes     = 128 << 10
)

type ReportIdentity struct {
	Ref       string          `json:"ref"`
	Kind      string          `json:"kind"`
	SHA256    string          `json:"sha256"`
	Available bool            `json:"available"`
	Policy    json.RawMessage `json:"policy,omitempty"`
}

// ReportSeal is immutable once committed. The prepaid document retains the
// exact output bytes so acknowledgement/persistence retries need no inference.
type ReportSeal struct {
	SourceRef string `json:"source_ref"`
	ReportRef string `json:"report_ref"`
	Body      []byte `json:"body"`
}

type ReportStep struct {
	Ref               string      `json:"ref"`
	Role              string      `json:"role"`
	Status            string      `json:"status"`
	Required          bool        `json:"required"`
	Superseded        bool        `json:"superseded"`
	Result            *RoleResult `json:"result,omitempty"`
	ContinuedByStepID string      `json:"continued_by_step_id,omitempty"`
}

// A covered historical gap remains visible without being treated as unfinished
// current work. Its original step is retained and linked to a trusted successor.
type ReportHistoricalGap struct {
	Code    string `json:"code"`
	StepRef string `json:"step_ref"`
}

type ReportRun struct {
	CampaignRef         string `json:"campaign_ref"`
	RunRef              string `json:"run_ref"`
	Status              string `json:"status"`
	StatisticsAvailable bool   `json:"statistics_available"`
	TestsTotal          int64  `json:"tests_total"`
	RawFindings         int64  `json:"raw_findings"`
}

type ReportFinding struct {
	FindingRef    string          `json:"finding_ref"`
	RunRefs       []string        `json:"run_refs"`
	Type          string          `json:"type"`
	Status        string          `json:"status"`
	Severity      string          `json:"severity"`
	EvidenceRef   string          `json:"evidence_ref"`
	EvidenceState string          `json:"evidence_state"`
	Evidence      json.RawMessage `json:"evidence"`
}

// ReportAttempt deliberately omits execution claims, request keys and private
// artifacts. Its result is copied from the task-owned immutable attempt ledger.
type ReportAttempt struct {
	Ref            string         `json:"ref"`
	StepRef        string         `json:"step_ref"`
	DelegationRef  string         `json:"delegation_ref"`
	FindingRef     string         `json:"finding_ref"`
	RunRef         string         `json:"run_ref"`
	EvidenceRef    string         `json:"evidence_ref"`
	SourceSnapshot ReportIdentity `json:"source_snapshot"`
	State          AttemptState   `json:"state"`
	Result         AttemptResult  `json:"result"`
}

type ReportSource struct {
	SchemaVersion          int                   `json:"schema_version"`
	Kind                   string                `json:"kind"`
	TaskID                 string                `json:"task_id"`
	SourceRef              string                `json:"source_ref"`
	Revision               int64                 `json:"revision"`
	FactsSHA256            string                `json:"facts_sha256"`
	Goal                   string                `json:"goal"`
	GoalVersion            int64                 `json:"goal_version"`
	GoalHistory            []GoalRevision        `json:"goal_history"`
	PlanVersion            int64                 `json:"plan_version"`
	State                  State                 `json:"state"`
	Inputs                 []ReportIdentity      `json:"inputs"`
	Constraints            []ReportIdentity      `json:"constraints"`
	ConstraintHistory      []string              `json:"constraint_history"`
	ApprovedConstraintsRef string                `json:"approved_constraints_ref"`
	Limits                 Limits                `json:"limits"`
	Usage                  Usage                 `json:"usage"`
	Steps                  []ReportStep          `json:"steps"`
	Runs                   []ReportRun           `json:"runs"`
	Findings               []ReportFinding       `json:"findings"`
	Attempts               []ReportAttempt       `json:"attempts"`
	Gaps                   []string              `json:"gaps"`
	BlockingGaps           []string              `json:"blocking_gaps"`
	HistoricalGaps         []ReportHistoricalGap `json:"historical_gaps,omitempty"`
	Continuations          []StepContinuation    `json:"continuations,omitempty"`
	UniqueFindings         int                   `json:"unique_findings"`
	ManifestComplete       bool                  `json:"manifest_complete"`
	CountsExact            bool                  `json:"counts_exact"`
	FindingRunAssociations int                   `json:"finding_run_associations"`
	RawFindings            int64                 `json:"raw_findings"`
	PlanningMode           PlanningMode          `json:"planning_mode,omitempty"`
}

// TaskReport references a complete immutable manifest in SourceRef. Advisory
// output never supplies factual counters or verdicts. Accounting is a later cut.
type TaskReport struct {
	SchemaVersion         int             `json:"schema_version"`
	Kind                  string          `json:"kind"`
	TaskID                string          `json:"task_id"`
	SourceRef             string          `json:"source_ref"`
	SourceSHA256          string          `json:"source_sha256"`
	FactsSHA256           string          `json:"facts_sha256"`
	ReporterDelegationRef string          `json:"reporter_delegation_ref,omitempty"`
	ReportingStatus       string          `json:"reporting_status"`
	ReporterRequired      bool            `json:"reporter_required"`
	PendingSteps          []ReportStep    `json:"pending_steps"`
	Fallback              bool            `json:"fallback"`
	Summary               string          `json:"summary"`
	PriorityFindingIDs    []string        `json:"priority_finding_ids"`
	Recommendations       json.RawMessage `json:"recommendations"`
	Limitations           []string        `json:"limitations"`
	Questions             []string        `json:"questions"`
	QuestionRefs          []string        `json:"question_refs"`
	QuestionCount         int             `json:"question_count"`
	Accounting            Usage           `json:"accounting"`
	AccountingRevision    int64           `json:"accounting_revision"`
	CreatedAt             time.Time       `json:"created_at"`
	CompletionEligible    bool            `json:"completion_eligible"`
	ManifestComplete      bool            `json:"manifest_complete"`
}
