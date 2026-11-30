package model

import "errors"

var ErrReproductionConflict = errors.New("reproduction attempt no longer owns this finding")

// A claimed attempt owns one generation of a finding's reproduction state.
type ReproductionAttempt struct {
	ID        string             `json:"id"`
	FindingID string             `json:"finding_id"`
	Runs      int                `json:"runs"`
	Status    ReproduceStatus    `json:"status"`
	Result    ReproductionResult `json:"result"`
}

// Public measurements omit response bodies, credentials and transport error text.
type ReproductionResult struct {
	Verdict         string               `json:"verdict"`
	ErrorCode       string               `json:"error_code,omitempty"`
	Runs            int                  `json:"runs"`
	CompletedRuns   int                  `json:"completed_runs"`
	MatchedRuns     int                  `json:"matched_runs"`
	HealthyControls int                  `json:"healthy_controls"`
	Samples         []ReproductionSample `json:"samples,omitempty"`
}

type ReproductionSample struct {
	Run        int    `json:"run"`
	Role       string `json:"role"`
	Outcome    string `json:"outcome"`
	HTTPStatus int    `json:"http_status,omitempty"`
	ObservedMs int64  `json:"observed_ms"`
	BodySHA256 string `json:"body_sha256,omitempty"`
	Matched    *bool  `json:"matched,omitempty"`
}

func (s ReproduceStatus) Terminal() bool {
	return s == ReproduceConfirmed || s == ReproduceNotReproduced || s == ReproduceFailed || s == ReproduceInconclusive
}
