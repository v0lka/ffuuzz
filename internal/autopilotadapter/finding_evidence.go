package autopilotadapter

import (
	"encoding/hex"
	"encoding/json"

	"ffuuzz/internal/autopilot"
	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"github.com/google/uuid"
)

const findingEvidencePayloadBytes = 24 << 10

// ProjectFindingEvidence bounds an already selected local source for role input.
// Callers validate source identity, membership and the canonical snapshot ID.
func ProjectFindingEvidence(source *operations.FindingEvidenceSource, runs []string, bundleID string) (autopilot.TriageFindingDetail, autopilot.TriageFindingEvidence) {
	f := source.Finding
	detail := autopilot.TriageFindingDetail{FindingRef: f.ID, RunRefs: append([]string{}, runs...), Type: "unknown", HistoricalStatus: "unknown", Severity: "unknown", HistoricalReproduceStatus: "unknown", HistoricalReproduceVerdict: "unknown"}
	// Every free-form persisted field stays local. Unknown values are not an
	// opportunity for stored HTTP/model text to enter another role's context.
	switch f.Type {
	case model.FindingTimeout, model.FindingServerError, model.FindingLatencyRegression, model.FindingRegexMatch, model.FindingStatusCodeChange, model.FindingResponseSize, model.FindingHeaderChange, model.FindingResponseDiff, model.FindingConnectionError, model.FindingOpenRedirect, model.FindingReflection, model.FindingIsolationForest, model.FindingEmbedding:
		detail.Type = string(f.Type)
	}
	switch f.Status {
	case model.FindingConfirmed, model.FindingUnconfirmed:
		detail.HistoricalStatus = string(f.Status)
	}
	switch f.Severity {
	case model.SeverityCritical, model.SeverityHigh, model.SeverityMedium, model.SeverityLow, model.SeverityInfo:
		detail.Severity = string(f.Severity)
	}
	switch f.ReproduceStatus {
	case "PENDING", "ENQUEUED", "RUNNING", "CONFIRMED", "NOT_REPRODUCED", "FAILED", "INCONCLUSIVE":
		detail.HistoricalReproduceStatus = f.ReproduceStatus
	}
	if f.ReproduceResult != nil {
		switch f.ReproduceResult.Verdict {
		case "confirmed", "not_reproduced", "inconclusive", "incomplete", "invalid_input", "unstable_control", "baseline_server_error", "comparison_limit":
			detail.HistoricalReproduceVerdict = f.ReproduceResult.Verdict
		}
	}
	evidence := autopilot.TriageFindingEvidence{EvidenceRef: uuid.NewSHA1(uuid.MustParse(bundleID), []byte(f.ID)).String(), FindingRef: f.ID, RunRefs: append([]string{}, runs...), ArtifactState: "missing", State: "unavailable"}
	if source.Artifact != nil {
		a := source.Artifact
		if canonicalID(a.ID) && a.FindingID == f.ID && (f.ArtifactID == "" || f.ArtifactID == a.ID) {
			evidence.ArtifactRef = a.ID
		}
		switch a.State {
		case "READY", "PENDING", "FAILED":
			evidence.ArtifactState = a.State
		default:
			evidence.ArtifactState = "unverified"
		}
		if decoded, err := hex.DecodeString(a.SHA256); err == nil && len(decoded) == 32 && hex.EncodeToString(decoded) == a.SHA256 {
			evidence.ArtifactSHA256 = a.SHA256
		}
	}
	if canonicalID(source.ArtifactRunID) {
		evidence.ArtifactRunRef = source.ArtifactRunID
	}
	if a := source.Artifact; a != nil && source.ArtifactSizeBytes > 0 && source.ArtifactSizeBytes <= contract.MaxAttemptArtifactBytes && source.ArtifactSizeBytes == a.SizeBytes && f.ArtifactID == a.ID && evidence.ArtifactRef == a.ID && a.State == "READY" && evidence.ArtifactSHA256 == a.SHA256 && evidence.ArtifactSHA256 != "" && canonicalID(f.RunID) && evidence.ArtifactRunRef == f.RunID {
		evidence.ArtifactSizeBytes = source.ArtifactSizeBytes
	}
	if source.State == "ready" || source.State == "insufficient_evidence" {
		evidence.State = source.State
	}
	evidence.Payload = boundedFindingEvidence(source.Evidence)
	var bounded model.FindingEvidence
	if json.Unmarshal(evidence.Payload, &bounded) != nil || bounded.State != "ready" {
		if evidence.State == "ready" {
			evidence.State = "insufficient_evidence"
		}
	}
	return detail, evidence
}

func boundedFindingEvidence(input *model.FindingEvidence) json.RawMessage {
	if input == nil {
		return json.RawMessage(`{"schema_version":3,"state":"insufficient_evidence","limitations":["evidence_unavailable"],"samples":[]}`)
	}
	copyEvidence := *input
	if input.MLScore != nil {
		// A saved model identifier is configuration text, not necessary evidence
		// for this role. Keep only the already bounded numerical receipt.
		score := *input.MLScore
		score.Model = ""
		copyEvidence.MLScore = &score
	}
	raw, _ := json.Marshal(copyEvidence)
	if len(raw) <= findingEvidencePayloadBytes {
		return raw
	}
	copyEvidence.Samples = []model.EvidenceSample{}
	copyEvidence.State = "insufficient_evidence"
	copyEvidence.Limitations = append(append([]string{}, copyEvidence.Limitations...), "evidence_output_limit")
	raw, _ = json.Marshal(copyEvidence)
	if len(raw) <= findingEvidencePayloadBytes {
		return raw
	}
	return json.RawMessage(`{"schema_version":3,"state":"insufficient_evidence","limitations":["evidence_output_limit"],"samples":[]}`)
}

func canonicalID(value string) bool {
	id, err := uuid.Parse(value)
	return err == nil && id.String() == value
}
