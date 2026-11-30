package model

const GRPCRunConfigVersion = 1
const GRPCRunAlgorithmVersion = "grpc-mutations/2"

// A native campaign is one run; its existing ID also identifies this immutable manifest.
// The allowlist deliberately excludes target addresses, message bytes, metadata and TLS material.
type GRPCRunManifest struct {
	Build            *BuildInfo `json:"build,omitempty"`
	ID               string     `json:"id"`
	ConfigVersion    int        `json:"config_version"`
	AlgorithmVersion string     `json:"algorithm_version"`
	Seed             int64      `json:"seed,string"`
	SchemaDigest     string     `json:"schema_digest"`
	RecordingID      string     `json:"recording_id,omitempty"`
	Operators        []string   `json:"operators"`
	MaxTests         int        `json:"max_tests"`
	MaxRPCs          int        `json:"max_rpcs"`
	DurationSec      int        `json:"duration_sec"`
	RPS              int        `json:"rps"`
	ConfirmRuns      int        `json:"confirm_runs"`
	Stream           bool       `json:"stream"`
	RequestMessages  int        `json:"request_messages"`
	RequestBytes     int        `json:"request_bytes"`
}
