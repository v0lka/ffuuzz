package contract

import "context"

const (
	MaxReconRecordings = 64
	MaxReconExchanges  = 512
)

// ReconMetadata is a bounded private storage projection. It contains no HTTP
// bodies, headers, query values, request IDs, or schema examples. Its paths are
// private and must be projected before a model-facing snapshot is published.
type ReconMetadata struct {
	Recordings []ReconRecording
	Exchanges  []ReconExchange
	Truncated  bool
}

type ReconRecording struct {
	ID, Kind, Scheme, Host string
	Port, EntryCount       int
	Oversized              bool
}

type ReconExchange struct {
	ID, RecordingID string
	Sequence        int
	Method, Path    string
	Status          int
	Oversized       bool
}

// ReconMetadataReader reads only explicitly selected recordings, in one
// database snapshot, and applies row/field limits before materializing data.
type ReconMetadataReader interface {
	ReadReconMetadata(context.Context, []string) (ReconMetadata, error)
}
