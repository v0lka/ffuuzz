package model

// MinimizationInfo describes a bounded search, not a claim of global minimality.
// The final proof belongs to the reduced request; original finding evidence is
// retained separately. Indices map the artifact back to its mutation trace.
type MinimizationInfo struct {
	Verdict             string               `json:"verdict"`
	Checks              int                  `json:"checks"`
	MaxChecks           int                  `json:"max_checks"`
	Changed             bool                 `json:"changed"`
	LimitReached        bool                 `json:"limit_reached"`
	KeptOriginalIndices []int                `json:"kept_original_indices"`
	OriginalSHA256      string               `json:"original_sha256"`
	ReducedSHA256       string               `json:"reduced_sha256,omitempty"`
	TimeoutEvidence     *TimeoutEvidence     `json:"timeout_evidence,omitempty"`
	ServerErrorEvidence *ServerErrorEvidence `json:"server_error_evidence,omitempty"`
	FormalEvidence      *FormalEvidence      `json:"formal_evidence,omitempty"`
}

// MinimizationRecord preserves the original replay inputs alongside the reduced
// artifact. MutationTrace continues to describe the generated original session.
type MinimizationRecord struct {
	OriginalSequenceCriterion    *SequenceCriterion `json:"original_sequence_criterion,omitempty"`
	Info                         *MinimizationInfo  `json:"info"`
	OriginalSession              RecordingSession   `json:"original_session,omitzero"`
	OriginalControlSession       RecordingSession   `json:"original_control_session,omitzero"`
	OriginalMatchedExchangeIndex int                `json:"original_matched_exchange_index"`
	OriginalsOmitted             bool               `json:"originals_omitted,omitempty"`
}
