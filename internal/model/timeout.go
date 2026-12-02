package model

import (
	"fmt"
	"time"
)

// RequestTimeout validates the campaign/artifact budget before unit conversion.
func RequestTimeout(milliseconds int64) (time.Duration, error) {
	if milliseconds < 1 || milliseconds > 120000 {
		return 0, fmt.Errorf("request timeout must be between 1 and 120000 milliseconds")
	}
	return time.Duration(milliseconds) * time.Millisecond, nil
}

// CampaignDuration returns zero for a test-count-only campaign.
func CampaignDuration(seconds int) (time.Duration, error) {
	if seconds < 0 || seconds > 86400 {
		return 0, fmt.Errorf("campaign duration must be between 0 and 86400 seconds")
	}
	return time.Duration(seconds) * time.Second, nil
}

// TimeoutSample records a single observation from a controlled replay.
type TimeoutSample struct {
	Run        int              `json:"run"`
	Role       string           `json:"role"` // control_before, candidate, control_after
	Outcome    string           `json:"outcome"`
	ObservedMs int64            `json:"observed_ms"`
	TimeoutMs  int64            `json:"timeout_ms"`
	HTTPStatus int              `json:"http_status,omitempty"`
	Phase      string           `json:"phase,omitempty"`
	Response   *ResponseCapture `json:"response,omitempty"`
}

// TimeoutEvidence is persisted with finding details and artifact criteria.
// Confirmation establishes a reproducible timeout difference, not its security cause.
type TimeoutEvidence struct {
	Verdict             string          `json:"verdict"`
	Runs                int             `json:"runs"`
	CompletedRuns       int             `json:"completed_runs"`
	MatchedRuns         int             `json:"matched_runs"`
	HealthyControlPairs int             `json:"healthy_control_pairs"`
	Samples             []TimeoutSample `json:"samples,omitempty"`
}
