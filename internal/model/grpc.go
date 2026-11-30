package model

import "time"

// GRPCMethod describes wire types without generating or executing user code.
type GRPCMethod struct {
	Path            string `json:"path"`
	InputType       string `json:"input_type"`
	OutputType      string `json:"output_type"`
	ClientStreaming bool   `json:"client_streaming"`
	ServerStreaming bool   `json:"server_streaming"`
}

// GRPCSchema retains a self-contained descriptor set separately from HTTP seeds.
// Descriptor bytes may contain custom options and never belong in public previews.
type GRPCSchema struct {
	ID            string       `json:"id"`
	Digest        string       `json:"digest"`
	CreatedAt     time.Time    `json:"created_at"`
	Entrypoints   []string     `json:"entrypoints"`
	FileCount     int          `json:"file_count"`
	Methods       []GRPCMethod `json:"methods"`
	DescriptorSet []byte       `json:"-"`
}

// GRPCMessage stores the unframed protobuf payload; JSON encodes []byte as base64.
// A stream is an ordered list of messages, rather than one HTTP response body.
type GRPCMessage struct {
	Payload   []byte `json:"payload_b64"`
	Truncated bool   `json:"truncated,omitempty"`
}

// GRPCExchange keeps native evidence separate from HTTP body/framing contracts.
// Metadata values are byte strings because gRPC also supports binary metadata.
type GRPCExchange struct {
	ClientStreaming  bool                `json:"client_streaming,omitempty"`
	ServerStreaming  bool                `json:"server_streaming,omitempty"`
	SchemaID         string              `json:"schema_id"`
	Method           string              `json:"method"`
	StartedAt        time.Time           `json:"started_at"`
	DurationMs       int64               `json:"duration_ms"`
	RequestMetadata  map[string][][]byte `json:"request_metadata,omitempty"`
	Requests         []GRPCMessage       `json:"requests"`
	ResponseHeaders  map[string][][]byte `json:"response_headers,omitempty"`
	Responses        []GRPCMessage       `json:"responses"`
	ResponseTrailers map[string][][]byte `json:"response_trailers,omitempty"`
	StatusCode       int32               `json:"status_code"`
	StatusMessage    string              `json:"status_message,omitempty"`
	StatusDetails    []byte              `json:"status_details_b64,omitempty"`
}
