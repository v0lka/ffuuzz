package model

import "time"

// Visualization limits bound retained metadata independently of campaign duration.
const (
	MaxVisualizationPoints    = 240
	MaxVisualizationEndpoints = 256
)

// CampaignVisualization describes the latest run's primary candidate exchanges.
// Controls, minimization, manual reproduction and transport retries are excluded.
type CampaignVisualization struct {
	Version            int                 `json:"version"`
	Available          bool                `json:"available"`
	RunStartedAt       time.Time           `json:"run_started_at"`
	UpdatedAt          time.Time           `json:"updated_at"`
	HistoryTruncated   bool                `json:"history_truncated"`
	EndpointsTruncated bool                `json:"endpoints_truncated"`
	TestsTotal         int64               `json:"tests_total"`
	FindingsTotal      int64               `json:"findings_total"`
	RequestsSent       int64               `json:"requests_sent"`
	RequestErrors      int64               `json:"request_errors"`
	LatencySamples     int64               `json:"latency_samples"`
	LatencySumMs       int64               `json:"latency_sum_ms"`
	Points             []CampaignTimePoint `json:"points"`
	Latency            []LatencyBucket     `json:"latency"`
	StatusCodes        []StatusCount       `json:"status_codes"`
	Endpoints          []EndpointCoverage  `json:"endpoints"`
}

// Rates use actual elapsed time between persisted observations, including idle time.
type CampaignTimePoint struct {
	At              time.Time `json:"at"`
	IntervalSeconds float64   `json:"interval_seconds"`
	TestsTotal      int64     `json:"tests_total"`
	FindingsTotal   int64     `json:"findings_total"`
	RequestsSent    int64     `json:"requests_sent"`
	TestsPerSec     float64   `json:"tests_per_sec"`
	FindingsPerSec  float64   `json:"findings_per_sec"`
}

// Buckets are disjoint; an omitted upper bound denotes the final +infinity bin.
type LatencyBucket struct {
	Label        string `json:"label"`
	UpperBoundMs *int64 `json:"upper_bound_ms,omitempty"`
	Count        int64  `json:"count"`
}

type StatusCount struct {
	Status int   `json:"status"`
	Count  int64 `json:"count"`
}

// Endpoint identity is the original normalized method/path, without query or host.
// MutationsApplied counts sent exchanges with operators, not generated payloads.
type EndpointCoverage struct {
	Method           string `json:"method"`
	Path             string `json:"path"`
	RequestsSent     int64  `json:"requests_sent"`
	MutationsApplied int64  `json:"mutations_applied"`
	Findings         int64  `json:"findings"`
	Errors           int64  `json:"errors"`
}

// Timeline metadata intentionally excludes bodies, mutation payloads and LLM text.
type FindingTimelineItem struct {
	ID           string        `json:"id" db:"id"`
	CreatedAt    time.Time     `json:"created_at" db:"created_at"`
	Type         FindingType   `json:"type" db:"type"`
	Status       FindingStatus `json:"status" db:"status"`
	Severity     Severity      `json:"severity" db:"severity"`
	Method       string        `json:"method" db:"method"`
	Endpoint     string        `json:"endpoint" db:"endpoint"`
	MutationType string        `json:"mutation_type" db:"mutation_type"`
}
