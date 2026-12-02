package model

import "time"

// Native reports carry metadata only, without replay seeds or wire evidence.
type GRPCReportCriterion struct {
	Kind       string `json:"kind"`
	StatusCode int32  `json:"status_code"`
}

type GRPCReportFinding struct {
	ID                string              `json:"id"`
	CampaignID        string              `json:"campaign_id"`
	SchemaID          string              `json:"schema_id"`
	Method            string              `json:"method"`
	CreatedAt         time.Time           `json:"created_at"`
	Criterion         GRPCReportCriterion `json:"criterion"`
	Operator          string              `json:"operator"`
	Field             string              `json:"field,omitempty"`
	Confirmed         bool                `json:"confirmed"`
	Runs              int                 `json:"confirmation_runs"`
	Matched           int                 `json:"confirmation_matched"`
	Reproduced        *bool               `json:"reproduced,omitempty"`
	ReproductionCalls int                 `json:"reproduction_calls"`
	ReproductionStats GRPCReplayStats     `json:"reproduction_stats"`
	EvidenceStored    bool                `json:"evidence_stored"`
	EvidenceTruncated bool                `json:"evidence_truncated"`
	MetadataTruncated bool                `json:"metadata_truncated"`
}

// AsOf covers campaign counters, findings and reproduction results in one snapshot.
type GRPCCampaignReportSnapshot struct {
	AsOf     time.Time           `json:"as_of"`
	Campaign GRPCCampaign        `json:"campaign"`
	Findings []GRPCReportFinding `json:"findings"`
}
