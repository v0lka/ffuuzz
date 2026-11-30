// Package model defines the core domain types shared across all ffuuzz packages.
package model

import (
	"time"
)

// TargetInfo describes the scheme, host, port, and path of a recorded target.
type TargetInfo struct {
	Scheme string `json:"scheme" db:"target_scheme"`
	Host   string `json:"host" db:"target_host"`
	Port   int    `json:"port" db:"target_port"`
	Path   string `json:"path" db:"target_path"`
}

// RecordingSession is a recorded HTTP session containing one or more exchanges.
type RecordingSession struct {
	SchemaVersion int    `json:"schema_version" db:"schema_version"`
	ID            string `json:"id" db:"id"`
	// Historical replay artifacts may omit these; stored recordings always provide them.
	Kind       RecordingKind `json:"kind,omitempty" db:"kind"`
	Source     string        `json:"source,omitempty" db:"source"`
	CreatedAt  time.Time     `json:"created_at" db:"created_at"`
	Target     TargetInfo    `json:"target"`
	Entries    []Exchange    `json:"entries,omitempty"`
	EntryCount int           `json:"entry_count,omitempty" db:"entry_count"`
}

type ParameterHint struct {
	Name          string   `json:"name"`
	Location      string   `json:"location"` // path, query, header, cookie, form или body
	JSONPointer   string   `json:"json_pointer,omitempty"`
	Type          string   `json:"type,omitempty"`
	Format        string   `json:"format,omitempty"`
	Required      bool     `json:"required,omitempty"`
	Minimum       *float64 `json:"minimum,omitempty"`
	Maximum       *float64 `json:"maximum,omitempty"`
	MinLength     *uint64  `json:"min_length,omitempty"`
	MaxLength     *uint64  `json:"max_length,omitempty"`
	Enum          []string `json:"enum,omitempty"`
	OriginalValue string   `json:"original_value,omitempty"`
	PathTemplate  string   `json:"path_template,omitempty"`
	// Retain OpenAPI wire encoding so boundary mutations keep parameter framing.
	PathStyle       string `json:"path_style,omitempty"`
	SerializedValue string `json:"serialized_value,omitempty"`
	ContentType     string `json:"content_type,omitempty"`
}

// RequestData holds the captured HTTP request fields.
type RequestData struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	Query  string `json:"query,omitempty"`
	// ForceQuery preserves a trailing '?' when the query itself is empty.
	ForceQuery    bool                `json:"force_query,omitempty"`
	Headers       map[string][]string `json:"headers,omitempty"`
	BodyB64       string              `json:"body_b64,omitempty"`
	BodyTruncated bool                `json:"body_truncated"`

	// HTTP1Framing selects a single, connection-closing malformed HTTP/1.1 probe.
	HTTP1Framing string `json:"http1_framing,omitempty"`

	SchemaHints []ParameterHint `json:"schema_hints,omitempty"`
}

// ResponseData holds the captured HTTP response fields.
type ResponseData struct {
	Status        int                 `json:"status"`
	Headers       map[string][]string `json:"headers,omitempty"`
	BodyB64       string              `json:"body_b64,omitempty"`
	BodyTruncated bool                `json:"body_truncated"`
}

// Exchange is a single request/response pair within a recording session.
type Exchange struct {
	ReplayState *ReplayState `json:"replay_state,omitempty"`
	RequestID   string       `json:"request_id"`
	StartedAt   time.Time    `json:"started_at"`
	DurationMs  int64        `json:"duration_ms"`
	Request     RequestData  `json:"request"`
	Response    ResponseData `json:"response"`
}

// TreeEntry holds a single row from the recordings tree aggregation query.
type TreeEntry struct {
	Scheme string `db:"target_scheme"`
	Host   string `db:"target_host"`
	Port   int    `db:"target_port"`
	Path   string `db:"target_path"`
	Count  int    `db:"cnt"`
}
