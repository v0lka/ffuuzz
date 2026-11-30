package model

// ServerErrorSample is one observation from a controlled 5xx replay.
// Snippet bytes are bounded and encoded to preserve non-text responses.
type ServerErrorSample struct {
	Run                int              `json:"run"`
	Role               string           `json:"role"`
	Outcome            string           `json:"outcome"`
	HTTPStatus         int              `json:"http_status,omitempty"`
	ObservedMs         int64            `json:"observed_ms"`
	TimeoutMs          int64            `json:"timeout_ms"`
	BodySize           int              `json:"body_size"`
	BodySHA256         string           `json:"body_sha256,omitempty"`
	ResponseSnippetB64 string           `json:"response_snippet_b64,omitempty"`
	Response           *ResponseCapture `json:"response,omitempty"`
}

// ServerErrorEvidence establishes a status difference on the current target.
// Dynamic response bytes are recorded, but do not determine reproducibility.
type ServerErrorEvidence struct {
	Verdict             string              `json:"verdict"`
	HTTPStatus          int                 `json:"http_status"`
	Runs                int                 `json:"runs"`
	CompletedRuns       int                 `json:"completed_runs"`
	MatchedRuns         int                 `json:"matched_runs"`
	HealthyControlPairs int                 `json:"healthy_control_pairs"`
	ControlStatuses     []int               `json:"control_statuses,omitempty"`
	Samples             []ServerErrorSample `json:"samples,omitempty"`
}
