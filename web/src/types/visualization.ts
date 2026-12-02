import type { CampaignStatus, FindingStatus, FindingType } from "./api";

// This snapshot covers only the latest run's primary candidate exchanges.
export interface CampaignVisualization {
    version: number;
    available: boolean;
    run_started_at: string;
    updated_at: string;
    history_truncated: boolean;
    endpoints_truncated: boolean;
    tests_total: number;
    findings_total: number;
    requests_sent: number;
    request_errors: number;
    latency_samples: number;
    latency_sum_ms: number;
    points:
        | {
              at: string;
              interval_seconds: number;
              tests_total: number;
              findings_total: number;
              requests_sent: number;
              tests_per_sec: number;
              findings_per_sec: number;
          }[]
        | null;
    latency: { label: string; upper_bound_ms?: number; count: number }[] | null;
    status_codes: { status: number; count: number }[] | null;
    endpoints: EndpointCoverage[] | null;
}
export interface EndpointCoverage {
    method: string;
    path: string;
    requests_sent: number;
    mutations_applied: number;
    findings: number;
    errors: number;
}
export interface VisualizationResponse {
    campaign_id: string;
    status: CampaignStatus;
    visualization: CampaignVisualization;
}
export interface TimelineItem {
    id: string;
    created_at: string;
    type: FindingType;
    status: FindingStatus;
    severity?: string;
    method: string;
    endpoint: string;
    mutation_type?: string;
}
export interface TimelineResponse {
    campaign_id: string;
    items: TimelineItem[];
    limit: number;
    offset: number;
}
