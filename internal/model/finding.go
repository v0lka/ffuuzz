package model

import (
	"time"
)

// FindingType classifies the kind of anomaly a finding represents.
type FindingType string

const FindingIsolationForest FindingType = "ISOLATION_FOREST_ANOMALY"
const FindingEmbedding FindingType = "EMBEDDING_ANOMALY"

const (
	FindingTimeout           FindingType = "TIMEOUT"
	FindingServerError       FindingType = "SERVER_ERROR"
	FindingLatencyRegression FindingType = "LATENCY_REGRESSION"
	FindingRegexMatch        FindingType = "REGEX_MATCH"
	// Keep formal detector classes distinct for storage, filtering and display.
	FindingStatusCodeChange FindingType = "STATUS_CODE_CHANGE"
	FindingResponseSize     FindingType = "RESPONSE_SIZE_CHANGE"
	FindingHeaderChange     FindingType = "HEADER_CHANGE"
	FindingResponseDiff     FindingType = "RESPONSE_DIFF"
	FindingConnectionError  FindingType = "CONNECTION_ERROR"
	FindingOpenRedirect     FindingType = "OPEN_REDIRECT"
	FindingReflection       FindingType = "REFLECTION"
)

// FindingStatus tracks whether a finding has been confirmed by triage
type FindingStatus string

const (
	FindingUnconfirmed FindingStatus = "UNCONFIRMED"
	FindingConfirmed   FindingStatus = "CONFIRMED"
)

// ReproduceStatus tracks the state of a reproduction attempt
type ReproduceStatus string

const (
	ReproducePending       ReproduceStatus = "PENDING"
	ReproduceEnqueued      ReproduceStatus = "ENQUEUED"
	ReproduceRunning       ReproduceStatus = "RUNNING"
	ReproduceFailed        ReproduceStatus = "FAILED"
	ReproduceNotReproduced ReproduceStatus = "NOT_REPRODUCED"
	ReproduceConfirmed     ReproduceStatus = "CONFIRMED"
	ReproduceInconclusive  ReproduceStatus = "INCONCLUSIVE"
)

// FindingDetails carries type-specific metrics for a finding
type FindingDetails struct {
	ML                  *MLScore             `json:"ml,omitempty"`
	BaselineMs          int64                `json:"baseline_ms,omitempty"`
	ObservedMs          int64                `json:"observed_ms,omitempty"`
	TimeoutMs           int64                `json:"timeout_ms,omitempty"`
	HTTPStatus          int                  `json:"http_status,omitempty"`
	TimeoutPhase        string               `json:"timeout_phase,omitempty"`
	TimeoutEvidence     *TimeoutEvidence     `json:"timeout_evidence,omitempty"`
	ServerErrorEvidence *ServerErrorEvidence `json:"server_error_evidence,omitempty"`
	FormalEvidence      *FormalEvidence      `json:"formal_evidence,omitempty"`
	Minimization        *MinimizationInfo    `json:"minimization,omitempty"`
	Grouping            *GroupingEvidence    `json:"grouping,omitempty"`
	RuleID              string               `json:"rule_id,omitempty"`
	LatencyThresholdMs  float64              `json:"latency_threshold_ms,omitempty"`
	ReflectionContext   string               `json:"reflection_context,omitempty"`
	ReflectionEncoding  string               `json:"reflection_encoding,omitempty"`
	CORSOrigin          string               `json:"cors_origin,omitempty"`
	CORSCredentialsSent bool                 `json:"cors_credentials_sent,omitempty"`
	// Statistics only describe completed responses against fresh live controls.
	Statistics *BaselineComparison `json:"statistics,omitempty"`

	// Regex detector context (populated for FindingRegexMatch)
	RegexPattern  string `json:"regex_pattern,omitempty"`
	MatchOffset   int    `json:"match_offset,omitempty"`
	MatchSnippet  string `json:"match_snippet,omitempty"`
	BodyTotalSize int    `json:"body_total_size,omitempty"`

	// Baseline/diff detector context.
	BaselineStatus      int      `json:"baseline_status,omitempty"`
	BaselineSize        int      `json:"baseline_size,omitempty"`
	ObservedSize        int      `json:"observed_size,omitempty"`
	SizeDeltaPercent    float64  `json:"size_delta_percent,omitempty"`
	BaselineSizeStdDev  float64  `json:"baseline_size_stddev,omitempty"`
	SizeStdDevs         float64  `json:"size_stddevs,omitempty"`
	HeaderName          string   `json:"header_name,omitempty"`
	HeaderChange        string   `json:"header_change,omitempty"`
	BaselineHeaderValue string   `json:"baseline_header_value,omitempty"`
	ObservedHeaderValue string   `json:"observed_header_value,omitempty"`
	NewJSONKeys         []string `json:"new_json_keys,omitempty"`
	JSONTypeChanges     []string `json:"json_type_changes,omitempty"`
	StackTracePattern   string   `json:"stack_trace_pattern,omitempty"`
	ConnectionErrorKind string   `json:"connection_error_kind,omitempty"`
	ConnectionError     string   `json:"connection_error,omitempty"`
	RedirectLocation    string   `json:"redirect_location,omitempty"`
	RedirectInput       string   `json:"redirect_input,omitempty"`
	ReflectedInput      string   `json:"reflected_input,omitempty"`
	ReflectionOffset    int      `json:"reflection_offset,omitempty"`

	// ExchangeIndex identifies which exchange in the artifact session
	// produced this finding (0-based). The companion field on the artifact
	// payload is MatchedExchangeIndex.
	ExchangeIndex int `json:"exchange_index,omitempty"`
}

// LLMAnalysis holds the structured result of an LLM-based triage analysis.
type LLMAnalysis struct {
	// Classification is the vulnerability class, e.g. "SQL Injection" or "No Vulnerability".
	Classification string `json:"classification"`
	// Severity is the LLM's severity assessment.
	Severity Severity `json:"severity"`
	// Confidence is the LLM's certainty score from 0.0 to 1.0.
	Confidence float64 `json:"confidence"`
	// Exploitability is a free-text assessment of exploitability.
	Exploitability string `json:"exploitability"`
	// Remediation is the recommended fix.
	Remediation string `json:"remediation"`
	// Description is a natural-language summary of the finding.
	Description string `json:"description"`
	// RootCause is a separately grounded hypothesis; formal findings stay unchanged.
	RootCause *LLMRootCause `json:"root_cause,omitempty"`
	// AnalyzedAt is when the analysis was performed.
	AnalyzedAt time.Time `json:"analyzed_at"`
	// ModelUsed is the LLM model that produced this analysis, for audit trails.
	ModelUsed string `json:"model_used"`
}

// Finding is an anomaly discovered during a fuzzing campaign.
type Finding struct {
	RunID               string              `json:"run_id,omitempty"`
	ID                  string              `json:"id" db:"id"`
	CampaignID          string              `json:"campaign_id" db:"campaign_id"`
	Type                FindingType         `json:"type" db:"type"`
	Status              FindingStatus       `json:"status" db:"status"`
	Signature           string              `json:"signature" db:"signature"`
	CreatedAt           time.Time           `json:"created_at" db:"created_at"`
	ConfirmedAt         *time.Time          `json:"confirmed_at,omitempty" db:"confirmed_at"`
	Method              string              `json:"method" db:"method"`
	Endpoint            string              `json:"endpoint" db:"endpoint"`
	Details             FindingDetails      `json:"details,omitempty"`
	SeedRecordingID     string              `json:"seed_recording_id,omitempty" db:"seed_recording_id"`
	ArtifactID          string              `json:"artifact_id,omitempty"`
	Minimized           bool                `json:"minimized" db:"minimized"`
	ReproduceAttemptID  string              `json:"reproduce_attempt_id,omitempty"`
	ReproduceResult     *ReproductionResult `json:"reproduce_result,omitempty"`
	ReproduceStatus     string              `json:"reproduce_status,omitempty" db:"reproduce_status"`
	ReproduceEnqueuedAt *time.Time          `json:"reproduce_enqueued_at,omitempty" db:"reproduce_enqueued_at"`
	ReproduceRuns       int                 `json:"reproduce_runs,omitempty" db:"reproduce_runs"`
	MutationType        string              `json:"mutation_type,omitempty" db:"mutation_type"`
	MutationPayload     string              `json:"mutation_payload,omitempty" db:"mutation_payload"`
	MutationOps         []string            `json:"mutation_ops,omitempty"`
	RegexPatterns       []string            `json:"regex_patterns,omitempty"`
	Severity            Severity            `json:"severity" db:"severity"`
	OWASPCategory       OWASPCategory       `json:"owasp_category" db:"owasp_category"`
	GroupID             *string             `json:"group_id,omitempty" db:"group_id"`
	Reproducibility     float64             `json:"reproducibility" db:"reproducibility"`
	// HumanReview is projected from immutable review history on reads, never
	// persisted as part of the detector's finding or formal assessment.
	HumanReview *FindingReviewSummary `json:"human_review,omitempty"`

	// DB-only JSONB
	DetailsJSON []byte `json:"-" db:"details"`

	// LLM analysis (optional enrichment from AI triage)
	LLMAnalysis     *LLMAnalysis `json:"llm_analysis,omitempty"`
	LLMAnalysisJSON []byte       `json:"-" db:"llm_analysis"`
}

// Severity represents the assessed severity of a finding
type Severity string

const (
	SeverityCritical Severity = "CRITICAL"
	SeverityHigh     Severity = "HIGH"
	SeverityMedium   Severity = "MEDIUM"
	SeverityLow      Severity = "LOW"
	SeverityInfo     Severity = "INFO"
)

// OWASPCategory maps a finding to an OWASP Top 10 2025 category
type OWASPCategory string

const (
	OWASPCatA01BrokenAccessControl      OWASPCategory = "A01_BROKEN_ACCESS_CONTROL"
	OWASPCatA02SecurityMisconfiguration OWASPCategory = "A02_SECURITY_MISCONFIGURATION"
	OWASPCatA03SoftwareSupplyChain      OWASPCategory = "A03_SOFTWARE_SUPPLY_CHAIN"
	OWASPCatA04CryptographicFailures    OWASPCategory = "A04_CRYPTOGRAPHIC_FAILURES"
	OWASPCatA05Injection                OWASPCategory = "A05_INJECTION"
	OWASPCatA06InsecureDesign           OWASPCategory = "A06_INSECURE_DESIGN"
	OWASPCatA07AuthenticationFailures   OWASPCategory = "A07_AUTHENTICATION_FAILURES"
	OWASPCatA08SoftwareDataIntegrity    OWASPCategory = "A08_SOFTWARE_DATA_INTEGRITY"
	OWASPCatA09SecurityLoggingAlerting  OWASPCategory = "A09_SECURITY_LOGGING_ALERTING"
	OWASPCatA10ExceptionalConditions    OWASPCategory = "A10_EXCEPTIONAL_CONDITIONS"
	OWASPCatUncategorized               OWASPCategory = "UNCATEGORIZED"
)
