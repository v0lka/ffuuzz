package model

// FindingEvidence is a bounded, derived view of local replay evidence. It contains
// no raw HTTP values and is independent of any model, provider or formal verdict.
type FindingEvidence struct {
	// Local feature context stays outside the existing public evidence/LLM JSON.
	FeatureContext    *FindingFeatureContext `json:"-"`
	SchemaVersion     int                    `json:"schema_version"`
	FindingID         string                 `json:"finding_id"`
	CampaignID        string                 `json:"campaign_id,omitempty"`
	ArtifactID        string                 `json:"artifact_id,omitempty"`
	FindingType       FindingType            `json:"finding_type"`
	State             string                 `json:"state"` // ready or insufficient_evidence
	Limitations       []string               `json:"limitations"`
	CandidateRequest  *EvidenceRequest       `json:"candidate_request,omitempty"`
	OriginalRequest   *EvidenceRequest       `json:"original_request,omitempty"`
	CandidateResponse *EvidenceResponse      `json:"candidate_response,omitempty"`
	OriginalResponse  *EvidenceResponse      `json:"original_candidate_response,omitempty"`
	Samples           []EvidenceSample       `json:"samples"`
	MLScore           *MLScore               `json:"ml_score,omitempty"`
}

// Sources are JSON paths into the verified artifact or the persisted finding.
// A control session supplies original requests, not fresh control responses.
type EvidenceRequest struct {
	Source          string       `json:"source"`
	ExchangeIndex   int          `json:"exchange_index"`
	Method          string       `json:"method"`
	PathSegments    int          `json:"path_segments"`
	QueryParameters int          `json:"query_parameters"`
	HeaderNames     []string     `json:"header_names"`
	Body            EvidenceBody `json:"body"`
}

type EvidenceResponse struct {
	Source        string       `json:"source"`
	ExchangeIndex int          `json:"exchange_index"`
	Status        int          `json:"status"`
	DurationMs    int64        `json:"duration_ms"`
	Body          EvidenceBody `json:"body"`
	HeaderCount   *int         `json:"header_count,omitempty"`
	ContentType   string       `json:"content_type,omitempty"`
}

type EvidenceSample struct {
	Source           string       `json:"source"`
	Run              int          `json:"run"`
	Role             string       `json:"role"`
	Outcome          string       `json:"outcome"`
	Status           int          `json:"status,omitempty"`
	DurationMs       int64        `json:"duration_ms"`
	Body             EvidenceBody `json:"body"`
	ObservedBytes    *int         `json:"observed_bytes,omitempty"`
	ResponseComplete *bool        `json:"response_complete,omitempty"`
	HeaderCount      *int         `json:"header_count,omitempty"`
	ContentType      string       `json:"content_type,omitempty"`
}

// ResponseCapture retains a bounded private replay prefix. ObservedBytes is the
// byte count read by the replayer, not Content-Length or the remote body's size.
// Ordinary finding reads omit BodyB64; the verified local artifact retains it.
type ResponseCapture struct {
	BodyB64       string `json:"body_b64,omitempty"`
	BodyOmitted   bool   `json:"body_omitted,omitempty"`
	CapturedBytes int    `json:"captured_bytes"`
	ObservedBytes int    `json:"observed_bytes"`
	Truncated     bool   `json:"truncated"`
	Complete      bool   `json:"complete"`
	HeaderCount   int    `json:"header_count"`
	ContentType   string `json:"content_type,omitempty"`
}

// JSONShape contains types and a small vocabulary of field names, never values.
// Diagnostics are fixed literal markers found in captured bytes, not a diagnosis.
// Truncated includes capture truncation; missing/invalid bytes stay explicit.
type EvidenceBody struct {
	State         string   `json:"state"`
	CapturedBytes int      `json:"captured_bytes"`
	Truncated     bool     `json:"truncated"`
	JSONShape     string   `json:"json_shape,omitempty"`
	Diagnostics   []string `json:"diagnostics,omitempty"`
}
