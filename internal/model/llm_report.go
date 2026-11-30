package model

import (
	"time"
)

// LLM reports are separate advisory jobs, never replacements for formal evidence.
type LLMReport struct {
	ID             string     `json:"report_id" db:"id"`
	CampaignID     string     `json:"campaign_id" db:"campaign_id"`
	Status         string     `json:"status" db:"status"`
	Advisory       bool       `json:"advisory" db:"advisory"`
	Selected       int        `json:"selected" db:"selected"`
	SourceAsOf     time.Time  `json:"source_as_of" db:"source_as_of"`
	CreatedAt      time.Time  `json:"created_at" db:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at" db:"updated_at"`
	DeadlineAt     time.Time  `json:"deadline_at" db:"deadline_at"`
	FinishedAt     *time.Time `json:"finished_at,omitempty" db:"finished_at"`
	InputSHA256    string     `json:"input_sha256" db:"input_sha256"`
	PromptVersion  string     `json:"prompt_version" db:"prompt_version"`
	ModelRequested string     `json:"model_requested" db:"model_requested"`
	ModelUsed      string     `json:"model_used,omitempty" db:"model_used"`
	ErrorCode      string     `json:"error_code,omitempty" db:"error_code"`
	OutcomeUnknown bool       `json:"outcome_unknown" db:"outcome_unknown"`
	Content        string     `json:"content,omitempty" db:"content"`
	KeyHash        string     `json:"-" db:"key_hash"`
	Fingerprint    string     `json:"-" db:"fingerprint"`
	Input          []byte     `json:"-" db:"input_json"`
}

// An empty selection means all findings in one bounded, consistent snapshot.
type LLMReportInput struct {
	FindingIDs []string `json:"finding_ids,omitempty"`
}
