package model

import (
	"time"
)

// CampaignStatus represents the lifecycle state of a fuzzing campaign.
type CampaignStatus string

const (
	CampaignCreated  CampaignStatus = "CREATED"
	CampaignStarting CampaignStatus = "STARTING"
	CampaignRunning  CampaignStatus = "RUNNING"
	CampaignStopping CampaignStatus = "STOPPING"
	CampaignStopped  CampaignStatus = "STOPPED"
	CampaignFinished CampaignStatus = "FINISHED"
	CampaignFailed   CampaignStatus = "FAILED"
)

// TargetURL holds the base URL for a fuzzing target.
type TargetURL struct {
	BaseURL string `json:"base_url"`
}

// CampaignLimits defines resource and duration constraints for a campaign,
// plus knobs that govern endpoint-aware fairness scheduling.
type CampaignLimits struct {
	Workers      int   `json:"workers"`
	RPS          int   `json:"rps"`
	MaxTests     int   `json:"max_tests"`
	DurationSec  int   `json:"duration_sec"`
	ReqTimeoutMs int64 `json:"req_timeout_ms"`

	// MinTestsPerEndpoint is the soft floor of tests every active endpoint
	// receives before the UCB1 selector takes over. 0 disables the floor.
	MinTestsPerEndpoint int `json:"min_tests_per_endpoint,omitempty"`

	// SequenceShare is the probability (0..1) that a generated task is a
	// session-mode task (mutates all exchanges) instead of a targeted
	// per-endpoint task. 0 disables session-mode completely; 1.0 emulates
	// the legacy whole-session behaviour.
	SequenceShare float64 `json:"sequence_share,omitempty"`

	// EndpointWeights overrides the per-endpoint scheduling weight
	// (and may disable specific endpoints). Empty means uniform weights
	// across all enabled endpoints.
	EndpointWeights []EndpointWeightOverride `json:"endpoint_weights,omitempty"`
}

// EndpointWeightOverride lets the user adjust the scheduler weight of, or
// fully disable, a specific (Method, Path) endpoint. Path is normalised at
// validation time via endpoint.NormalizePath. An empty Method matches every
// HTTP method on the given Path.
type EndpointWeightOverride struct {
	Method   string  `json:"method,omitempty"`
	Path     string  `json:"path"`
	Weight   float64 `json:"weight,omitempty"`
	Disabled bool    `json:"disabled,omitempty"`
}

// AnomalyConfig controls which anomaly detectors are active.
type AnomalyConfig struct {
	Detect5xx         bool     `json:"detect_5xx"`
	LatencyMultiplier float64  `json:"latency_multiplier"`
	LatencyMinMs      int64    `json:"latency_min_ms,omitempty"`
	LatencyMinDeltaMs int64    `json:"latency_min_delta_ms,omitempty"`
	RegexPatterns     []string `json:"regex_patterns,omitempty"`

	DetectStatusCodeChanges bool     `json:"detect_status_code_changes"`
	StatusCodeWhitelist     []int    `json:"status_code_whitelist,omitempty"`
	StatusCodeBlacklist     []int    `json:"status_code_blacklist,omitempty"`
	DetectResponseSize      bool     `json:"detect_response_size"`
	ResponseSizePercent     float64  `json:"response_size_percent,omitempty"`
	ResponseSizeStdDev      float64  `json:"response_size_stddev,omitempty"`
	ResponseSizeMinDelta    int      `json:"response_size_min_delta,omitempty"`
	DiffIgnoreJSONPaths     []string `json:"diff_ignore_json_paths,omitempty"`
	ReflectionMarker        string   `json:"reflection_marker,omitempty"`
	DetectHeaderChanges     bool     `json:"detect_header_changes"`
	DetectDiff              bool     `json:"detect_diff"`
	DetectConnectionResets  bool     `json:"detect_connection_resets"`
	DetectRedirects         bool     `json:"detect_redirects"`
	DetectReflections       bool     `json:"detect_reflections"`
}

// TriageConfig controls finding confirmation and minimization behaviour.
type TriageConfig struct {
	ConfirmRuns        int  `json:"confirm_runs"`
	EnableMinimization bool `json:"enable_minimization"`
}

// CampaignConfig aggregates all configuration for a fuzzing campaign.
type CampaignConfig struct {
	Reproducibility RunInputRetention `json:"reproducibility,omitempty"`
	// Select a server-owned connection without persisting its credentials.
	LLMBackend      string           `json:"llm_backend,omitempty"`
	ML              MLConfig         `json:"ml,omitempty"`
	Baseline        BaselineConfig   `json:"baseline,omitempty"`
	Target          TargetURL        `json:"target"`
	Limits          CampaignLimits   `json:"limits"`
	Mutations       MutationConfig   `json:"mutations"`
	Anomaly         AnomalyConfig    `json:"anomaly"`
	Triage          TriageConfig     `json:"triage"`
	ExtractionRules []ExtractionRule `json:"extraction_rules,omitempty"`
}

// ExtractionRule defines how to extract a variable from a response for
// stateful replay (Spec 9.2: variable extraction via regex).
type ExtractionRule struct {
	Name   string `json:"name"`             // variable name for {{var}} substitution
	Source string `json:"source"`           // "body" or "header"
	Header string `json:"header,omitempty"` // header name (if Source == "header")
	Regex  string `json:"regex"`            // regex with a capture group
}

// CampaignProgress tracks the runtime progress counters for a campaign.
type CampaignProgress struct {
	TestsDone     int64 `json:"tests_done"`
	FindingsTotal int   `json:"findings_total"`
}

// Campaign is the top-level entity representing a fuzzing campaign.
type Campaign struct {
	ActiveRunID  string            `json:"active_run_id,omitempty"`
	Traffic      ExecutionStats    `json:"-"`
	ID           string            `json:"id" db:"id"`
	Name         string            `json:"name" db:"name"`
	Status       CampaignStatus    `json:"status" db:"status"`
	CreatedAt    time.Time         `json:"created_at" db:"created_at"`
	UpdatedAt    time.Time         `json:"updated_at" db:"updated_at"`
	StartedAt    *time.Time        `json:"started_at,omitempty" db:"started_at"`
	FinishedAt   *time.Time        `json:"finished_at,omitempty" db:"finished_at"`
	RecordingIDs []string          `json:"recording_ids,omitempty"`
	Config       CampaignConfig    `json:"-"`
	Progress     *CampaignProgress `json:"progress,omitempty"`
	Execution    ExecutionStats    `json:"execution" db:"-"`

	// Runtime counters are persisted separately and omitted from public views.
	TestsDone     int64 `json:"-" db:"tests_done"`
	RunTestsStart int64 `json:"-" db:"run_tests_start"`
	FindingsN     int   `json:"-" db:"findings_total"`
}

// CampaignStats is the aggregated statistics snapshot for a campaign
type CampaignStats struct {
	RunID                    string                  `json:"run_id,omitempty"`
	IsolationForestAnomalies int                     `json:"isolation_forest_anomalies"`
	EmbeddingAnomalies       int                     `json:"embedding_anomalies"`
	Notifications            *CampaignNotifications  `json:"notifications,omitempty"`
	CampaignID               string                  `json:"campaign_id"`
	Status                   CampaignStatus          `json:"status"`
	TestsTotal               int64                   `json:"tests_total"`
	TestsPerSec              float64                 `json:"tests_per_sec"`
	Timeouts                 int                     `json:"timeouts"`
	ServerErrors             int                     `json:"server_errors"`
	LatencyRegressions       int                     `json:"latency_regressions"`
	RegexMatches             int                     `json:"regex_matches"`
	StatusCodeChanges        int                     `json:"status_code_changes"`
	ResponseSizeChanges      int                     `json:"response_size_changes"`
	HeaderChanges            int                     `json:"header_changes"`
	ResponseDiffs            int                     `json:"response_diffs"`
	ConnectionErrors         int                     `json:"connection_errors"`
	OpenRedirects            int                     `json:"open_redirects"`
	Reflections              int                     `json:"reflections"`
	LastActivityAt           time.Time               `json:"last_activity_at"`
	RecordingSelection       RecordingSelectionStats `json:"recording_selection"`
	Execution                ExecutionStats          `json:"execution"`
}

// Notification counters contain no endpoint, payload or authentication data.
type CampaignNotifications struct {
	CriticalCount    int64  `json:"critical_count" db:"critical_count"`
	LatestCriticalID string `json:"latest_critical_id,omitempty" db:"latest_critical_id"`
}

// RecordingSelectionStats describes the current campaign selection, never sent traffic.
type RecordingSelectionStats struct {
	Available bool `json:"available"`
	Selected  int  `json:"selected"`
	Found     int  `json:"found"`
	Exchanges int  `json:"exchanges"`
}
