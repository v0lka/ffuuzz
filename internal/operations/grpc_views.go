package operations

import (
	"time"

	"ffuuzz/internal/model"
)

// Public projections omit protobuf payloads, addresses and metadata values.
type GRPCRecordingView struct {
	ID                  string    `json:"id"`
	CreatedAt           time.Time `json:"created_at"`
	SchemaID            string    `json:"schema_id"`
	StreamingShapeKnown bool      `json:"streaming_shape_known"`
	Method              string    `json:"method"`
	ClientStreaming     bool      `json:"client_streaming"`
	ServerStreaming     bool      `json:"server_streaming"`
	RequestMessages     int       `json:"request_messages"`
	ResponseMessages    int       `json:"response_messages"`
	RequestBytes        int       `json:"request_bytes"`
	ResponseBytes       int       `json:"response_bytes"`
	StatusCode          int32     `json:"status_code"`
	DurationMs          int64     `json:"duration_ms"`
	Incomplete          bool      `json:"incomplete"`
	Redacted            bool      `json:"redacted"`
}
type GRPCFindingView struct {
	ID                string                `json:"id"`
	CampaignID        string                `json:"campaign_id"`
	SchemaID          string                `json:"schema_id"`
	Method            string                `json:"method"`
	CreatedAt         time.Time             `json:"created_at"`
	Criterion         model.GRPCCriterion   `json:"criterion"`
	Operator          string                `json:"operator"`
	Field             string                `json:"field"`
	Confirmed         bool                  `json:"confirmed"`
	Runs              int                   `json:"runs"`
	Matched           int                   `json:"matched"`
	Reproduced        *bool                 `json:"reproduced"`
	ReproductionCalls int                   `json:"reproduction_calls"`
	ReproductionStats model.GRPCReplayStats `json:"reproduction_stats"`
	EvidenceTruncated bool                  `json:"evidence_truncated"`
	Classification    string                `json:"classification"`
	Redacted          bool                  `json:"redacted"`
}

// A page retains its protocol-specific item type in the generated contract.
type GRPCListView[T any] struct {
	Items    []T  `json:"items"`
	Limit    int  `json:"limit"`
	Offset   int  `json:"offset"`
	Redacted bool `json:"redacted"`
}
