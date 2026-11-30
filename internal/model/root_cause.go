package model

// Root-cause categories describe error hypotheses, not vulnerability verdicts.
const (
	RootCauseUnknown              = "unknown"
	RootCauseDatabaseError        = "database_error"
	RootCauseXMLProcessingError   = "xml_processing_error"
	RootCauseJSONProcessingError  = "json_processing_error"
	RootCauseUnhandledException   = "unhandled_exception"
	RootCauseResourceLimit        = "resource_limit"
	RootCauseUpstreamFailure      = "upstream_failure"
	RootCauseDiagnosticDisclosure = "diagnostic_disclosure"
)

// References address the accepted FindingEvidence snapshot, never files or URLs.
type RootCauseReference struct {
	Source string `json:"source"`
	Marker string `json:"marker"`
}

// Advisory metadata is assigned locally after checking the model's references.
// Older saved analyses omit this enrichment and remain readable.
type LLMRootCause struct {
	SchemaVersion int                  `json:"schema_version"`
	Advisory      bool                 `json:"advisory"`
	State         string               `json:"state"`
	Category      string               `json:"category"`
	Confidence    float64              `json:"confidence"`
	Summary       string               `json:"summary"`
	Evidence      []RootCauseReference `json:"evidence"`
	Limitations   []string             `json:"limitations"`
}
