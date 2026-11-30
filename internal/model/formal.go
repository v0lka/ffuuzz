package model

// FormalEvidence describes controlled confirmation of a single rule at one
// exchange. Samples retain bounded private response prefixes and metadata.
type FormalEvidence struct {
	Verdict        string         `json:"verdict"`
	RuleID         string         `json:"rule_id"`
	Runs           int            `json:"runs"`
	CompletedRuns  int            `json:"completed_runs"`
	MatchedRuns    int            `json:"matched_runs"`
	ControlSamples int            `json:"control_samples"`
	Samples        []FormalSample `json:"samples"`
}

type FormalSample struct {
	Run        int              `json:"run"`
	Role       string           `json:"role"`
	Outcome    string           `json:"outcome"`
	HTTPStatus int              `json:"http_status,omitempty"`
	ObservedMs int64            `json:"observed_ms"`
	BodySize   int              `json:"body_size"`
	BodySHA256 string           `json:"body_sha256,omitempty"`
	Matched    bool             `json:"matched"`
	Response   *ResponseCapture `json:"response,omitempty"`
}
