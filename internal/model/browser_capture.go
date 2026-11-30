package model

import "time"

// Browser capture owns a manual process, not an ordered replay scenario.
type BrowserCaptureConfig struct {
	ID             string   `json:"id"`
	TargetURL      string   `json:"target_url"`
	AllowedOrigins []string `json:"allowed_origins"`
}

type BrowserAvailability struct {
	Available bool   `json:"available"`
	Code      string `json:"code"`
	Version   string `json:"version,omitempty"`
}

type BrowserCaptureStats struct {
	Requests  int64 `json:"requests"`
	Attempted int64 `json:"attempted"`
	Saved     int64 `json:"saved"`
	Failed    int64 `json:"failed"`
	Blocked   int64 `json:"blocked"`
	Truncated int64 `json:"truncated"`
	InFlight  int64 `json:"in_flight"`
}

// Fixed diagnostics fit the prepaid control row even when evidence is full.
type BrowserCaptureProgress struct {
	Status              string              `json:"status"`
	UpdatedAt           time.Time           `json:"updated_at"`
	StartedAt           *time.Time          `json:"started_at,omitempty"`
	CompletedAt         *time.Time          `json:"completed_at,omitempty"`
	Stats               BrowserCaptureStats `json:"stats"`
	Partial             bool                `json:"partial"`
	Reason              string              `json:"reason,omitempty"`
	LastBlockedReason   string              `json:"last_blocked_reason,omitempty"`
	LastBlockedOrigin   string              `json:"last_blocked_origin,omitempty"`
	ProcessExited       bool                `json:"process_exited"`
	ProfileRemoved      bool                `json:"profile_removed"`
	FinalizationPending bool                `json:"finalization_pending"`
}

type BrowserCaptureSession struct {
	BrowserCaptureConfig
	CreatedAt time.Time `json:"created_at"`
	BrowserCaptureProgress
}

type BrowserCaptureRecording struct {
	Method         string    `json:"method,omitempty"`
	Path           string    `json:"path,omitempty"`
	Origin         string    `json:"origin,omitempty"`
	ResponseStatus int       `json:"response_status,omitempty"`
	BodyTruncated  bool      `json:"body_truncated"`
	ID             string    `json:"id"`
	RecordingID    *string   `json:"recording_id"`
	CreatedAt      time.Time `json:"created_at"`
}

type BrowserCaptureSessionsPage struct {
	Items   []BrowserCaptureSession `json:"items"`
	Limit   int                     `json:"limit"`
	Offset  int                     `json:"offset"`
	HasMore bool                    `json:"has_more"`
}

type BrowserCaptureRecordingsPage struct {
	Items   []BrowserCaptureRecording `json:"items"`
	Limit   int                       `json:"limit"`
	Offset  int                       `json:"offset"`
	HasMore bool                      `json:"has_more"`
}
