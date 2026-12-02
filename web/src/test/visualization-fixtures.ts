import type { CampaignVisualization, EndpointCoverage } from "@/types/visualization";

export const endpointFixture: EndpointCoverage = { method: "GET", path: "/items/{_}", requests_sent: 12, mutations_applied: 10, findings: 1, errors: 2 };
export function visualizationFixture(overrides: Partial<CampaignVisualization> = {}): CampaignVisualization {
    return {
        version: 1, available: true, run_started_at: "2026-10-16T10:00:00Z", updated_at: "2026-10-16T10:00:02Z",
        history_truncated: false, endpoints_truncated: false, tests_total: 6, findings_total: 1, requests_sent: 12,
        request_errors: 2, latency_samples: 10, latency_sum_ms: 120,
        points: [{ at: "2026-10-16T10:00:02Z", interval_seconds: 2, tests_total: 6, findings_total: 1, requests_sent: 12, tests_per_sec: 3, findings_per_sec: 0.5 }],
        latency: [{ label: "0–10 ms", upper_bound_ms: 10, count: 6 }, { label: ">10 ms", count: 4 }],
        status_codes: [{ status: 200, count: 9 }, { status: 500, count: 1 }], endpoints: [endpointFixture], ...overrides,
    };
}
