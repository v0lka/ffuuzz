package model

import "time"

// CaptureStatus describes acknowledgements from the live proxy recorder only.
// Failed means persistence was not acknowledged, including uncertain commits.
// Counters live in memory and restart with the recorder instance.
type CaptureStatus struct {
	Available         bool                 `json:"available"`
	Since             time.Time            `json:"since"`
	Attempted         int64                `json:"attempted"`
	Saved             int64                `json:"saved"`
	Failed            int64                `json:"failed"`
	InFlight          int64                `json:"in_flight"`
	Failures          CaptureFailures      `json:"failures"`
	LastFailureAt     *time.Time           `json:"last_failure_at,omitempty"`
	LastFailureReason CaptureFailureReason `json:"last_failure_reason,omitempty"`
}

type CaptureFailureReason string

const (
	CaptureAdmissionTimeout CaptureFailureReason = "admission_timeout"
	CaptureWriteTimeout     CaptureFailureReason = "write_timeout"
	CaptureCanceled         CaptureFailureReason = "canceled"
	CaptureStorageLimit     CaptureFailureReason = "storage_limit"
	CaptureInvalidRecord    CaptureFailureReason = "invalid_record"
	CaptureClosed           CaptureFailureReason = "closed"
	CaptureWriteError       CaptureFailureReason = "write_error"
)

// Fixed categories keep public diagnostics private and metric cardinality bounded.
type CaptureFailures struct {
	AdmissionTimeout int64 `json:"admission_timeout"`
	WriteTimeout     int64 `json:"write_timeout"`
	Canceled         int64 `json:"canceled"`
	StorageLimit     int64 `json:"storage_limit"`
	InvalidRecord    int64 `json:"invalid_record"`
	Closed           int64 `json:"closed"`
	WriteError       int64 `json:"write_error"`
}
