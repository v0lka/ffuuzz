package autopilot

import (
	"context"
	"encoding/json"

	"ffuuzz/internal/autopilot/contract"
)

// TriagePorts expose immutable redacted reads and optional server-derived source
// identity. The source contains no artifact path, transport or executable bytes.
type TriagePorts struct {
	Input    func(context.Context, RoleBinding) (TriageInputInfo, error)
	Detail   func(context.Context, RoleBinding, string) (TriageFindingDetail, error)
	Evidence func(context.Context, RoleBinding, string) (TriageFindingEvidence, error)
	Source   func(context.Context, RoleBinding, string, string) (contract.AttemptSource, error)
}

type TriageInputInfo struct {
	FindingRefs []string `json:"finding_refs"`
	RunRefs     []string `json:"run_refs"`
	Truncated   bool     `json:"truncated"`
}

// Historical fields describe the captured finding, never a new verification.
type TriageFindingDetail struct {
	FindingRef                 string   `json:"finding_ref"`
	RunRefs                    []string `json:"run_refs"`
	Type                       string   `json:"type"`
	HistoricalStatus           string   `json:"historical_status"`
	Severity                   string   `json:"severity"`
	HistoricalReproduceStatus  string   `json:"historical_reproduce_status"`
	HistoricalReproduceVerdict string   `json:"historical_reproduce_verdict"`
}

// ArtifactRunRef records the artifact's original provenance. RunRefs identify
// the selected occurrences and may differ after finding deduplication.
type TriageFindingEvidence struct {
	EvidenceRef       string          `json:"evidence_ref"`
	FindingRef        string          `json:"finding_ref"`
	RunRefs           []string        `json:"run_refs"`
	ArtifactRef       string          `json:"artifact_ref"`
	ArtifactState     string          `json:"artifact_state"`
	ArtifactSHA256    string          `json:"artifact_sha256"`
	ArtifactSizeBytes int64           `json:"artifact_size_bytes,omitempty"`
	ArtifactRunRef    string          `json:"artifact_run_ref"`
	State             string          `json:"state"`
	Payload           json.RawMessage `json:"payload"`
}
