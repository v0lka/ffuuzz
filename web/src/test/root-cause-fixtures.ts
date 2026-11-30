import type { LLMRootCause } from "@/types/rootCause";
import type { FindingAnalysisAttempt } from "@/types/assessment";
import { analysisFixture, attemptFixture } from "./assessment-fixtures";

// Historical root-cause fixtures intentionally differ from today's finding evidence.
export const hypothesisFixture: LLMRootCause = {
    schema_version: 1, advisory: true, state: "hypothesis", category: "database_error", confidence: 0.55,
    summary: "A database-related error marker was observed; the cause remains unverified.",
    evidence: [{ source: "candidate_response.body.diagnostics[0]", marker: "sqlstate" }],
    limitations: ["advisory_only", "not_causal_proof", "diagnostic_markers_may_be_reflected", "raw_error_text_omitted", "live_controls_missing"],
};
export const unknownRootCauseFixture: LLMRootCause = {
    schema_version: 1, advisory: true, state: "insufficient_evidence", category: "unknown", confidence: 0,
    summary: "The available observations do not support a specific root-cause hypothesis.", evidence: [],
    limitations: ["advisory_only", "not_causal_proof", "raw_error_text_omitted"],
};
export const rootCauseAttemptFixture: FindingAnalysisAttempt = { ...attemptFixture, id: "batch-root-cause-attempt", analysis: { ...analysisFixture, root_cause: hypothesisFixture } };
export const rootCauseInputFixture = { schema_version: rootCauseAttemptFixture.evidence_schema_version, finding_id: rootCauseAttemptFixture.finding_id, state: "ready", candidate_response: { body: { state: "values_omitted", captured_bytes: 35, truncated: false, diagnostics: ["sqlstate"] } }, limitations: ["live_controls_missing", "raw_error_text_omitted"] };
