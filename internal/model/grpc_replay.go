package model

import (
	"encoding/json"
	"errors"
)

// Shared errors cross the replay interface without coupling domain operations
// to transport packages or disclosing SDK diagnostics.
var (
	ErrGRPCInput            = errors.New("invalid gRPC replay input")
	ErrGRPCSchema           = errors.New("invalid gRPC replay schema or method")
	ErrGRPCStreaming        = errors.New("streaming RPC is not supported by unary replay")
	ErrGRPCLimit            = errors.New("gRPC replay limit exceeded")
	ErrGRPCTLS              = errors.New("invalid gRPC TLS configuration")
	ErrGRPCUnavailable      = errors.New("gRPC traffic gate is unavailable")
	ErrGRPCNotFound         = errors.New("gRPC history object not found")
	ErrGRPCIdentityConflict = errors.New("gRPC object identity conflict")
)

// Replay inputs use inline material only; no server paths or resolver schemes.
type GRPCReplayInput struct {
	Stream           bool                `json:"stream,omitempty"`
	Messages         []GRPCMessageInput  `json:"messages,omitempty"`
	MaxMessages      int                 `json:"max_messages,omitempty"`
	MaxTotalBytes    int                 `json:"max_total_bytes,omitempty"`
	SchemaID         string              `json:"schema_id"`
	TargetURL        string              `json:"target_url"`
	Method           string              `json:"method"`
	RequestJSON      string              `json:"request_json,omitempty"`
	PayloadB64       *string             `json:"payload_b64,omitempty"`
	Metadata         map[string][]string `json:"metadata,omitempty"`
	TLS              GRPCReplayTLS       `json:"tls,omitempty"`
	TimeoutMs        int                 `json:"timeout_ms,omitempty"`
	MaxResponseBytes int                 `json:"max_response_bytes,omitempty"`
}

// Finite input sequences allow client and bidirectional streaming without scripts.
type GRPCMessageInput struct {
	RequestJSON string  `json:"request_json,omitempty"`
	PayloadB64  *string `json:"payload_b64,omitempty"`
}

// An explicit empty stream differs from the default single empty message.
// Preserve that distinction in cloning and durable request fingerprints.
func (in GRPCReplayInput) MarshalJSON() ([]byte, error) {
	type wire GRPCReplayInput
	out := struct {
		wire
		Messages *[]GRPCMessageInput `json:"messages,omitempty"`
	}{wire: wire(in)}
	if in.Messages != nil {
		out.Messages = &in.Messages
	}
	return json.Marshal(out)
}

// Custom trust and mutual TLS never disable certificate or hostname validation.
type GRPCReplayTLS struct {
	RootCAPEM     string `json:"root_ca_pem,omitempty"`
	ClientCertPEM string `json:"client_cert_pem,omitempty"`
	ClientKeyPEM  string `json:"client_key_pem,omitempty"`
}

// Counters describe RPC transport events, excluding TCP handshake packets.
// Header emission does not prove application processing by the target.
type GRPCReplayStats struct {
	Attempts         int `json:"attempts"`
	HeadersSent      int `json:"headers_sent"`
	MessagesSent     int `json:"messages_sent"`
	HeadersReceived  int `json:"headers_received"`
	MessagesReceived int `json:"messages_received"`
	RetriesRejected  int `json:"retries_rejected"`
}

// Stages describe transport progress, not target application processing.
type GRPCFailureStage string

const (
	GRPCFailureBeforeSend GRPCFailureStage = "BEFORE_SEND"
	GRPCFailureAfterSend  GRPCFailureStage = "AFTER_SEND"
)

// Raw evidence goes only to private history and mutation/confirmation services.
// Public operation receipts use a separate allowlisted projection.
type GRPCReplayResult struct {
	ResponseLimit       bool
	InputIncomplete     bool
	Exchange            GRPCExchange
	Stats               GRPCReplayStats
	QueueWaitMs         int64
	ResponseBytes       int
	ResponseDecodeError bool
	FailureCode         string
	FailureStage        GRPCFailureStage
}
