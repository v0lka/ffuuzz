import type { Finding, FindingEvidence } from "@/types/api";

export const findingFixture: Finding = {
    id: "finding-1", campaign_id: "campaign-1", type: "SERVER_ERROR", status: "UNCONFIRMED",
    signature: "signature-1", created_at: "2026-10-16T12:00:00Z", method: "POST", endpoint: "/api/items",
    details: { http_status: 500 }, minimized: true,
};

const body = { state: "json_shape", captured_bytes: 32, truncated: true, json_shape: '{"id":"number"}' };
export const evidenceFixture: FindingEvidence = {
    schema_version: 1, finding_id: findingFixture.id, finding_type: findingFixture.type, state: "ready",
    limitations: ["live_control_body_unavailable", "capture_truncated"],
    original_request: { source: "artifact.formal_control_session.entries[2].request", exchange_index: 2, method: "POST", path_segments: 2, query_parameters: 0, header_names: ["content-type"], body },
    candidate_request: { source: "artifact.session.entries[0].request", exchange_index: 0, method: "POST", path_segments: 2, query_parameters: 1, header_names: ["content-type"], body },
    original_candidate_response: { source: "artifact.original_session.entries[2].response", exchange_index: 2, status: 500, duration_ms: 12, body },
    samples: [
        { source: "finding.details.server_error_evidence.samples[0]", run: 1, role: "control", outcome: "response", status: 200, duration_ms: 5, body: { state: "missing", captured_bytes: 0, truncated: false } },
        { source: "finding.details.server_error_evidence.samples[1]", run: 1, role: "candidate", outcome: "response", status: 500, duration_ms: 13, body },
    ],
};
