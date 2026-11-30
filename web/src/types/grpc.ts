import type { GRPCCampaign as WireGRPCCampaign } from "./control-api.generated";

// Native campaign history follows the generated wire contract, including legacy omissions.
export type GRPCCampaign = WireGRPCCampaign;

// Native gRPC summaries deliberately omit private messages and metadata values.
export interface GRPCMethod {
    path: string;
    input_type: string;
    output_type: string;
    client_streaming: boolean;
    server_streaming: boolean;
}
export interface GRPCSchema {
    id: string;
    digest: string;
    created_at: string;
    entrypoints: string[];
    file_count: number;
    method_count: number;
    methods: GRPCMethod[];
    next_offset?: number;
}
export interface GRPCStats {
    attempts: number;
    headers_sent: number;
    messages_sent: number;
    headers_received: number;
    messages_received: number;
    retries_rejected: number;
}
export interface GRPCRecording {
    id: string;
    created_at: string;
    schema_id: string;
    streaming_shape_known: boolean;
    method: string;
    client_streaming: boolean;
    server_streaming: boolean;
    request_messages: number;
    response_messages: number;
    request_bytes: number;
    response_bytes: number;
    status_code: number;
    duration_ms: number;
    incomplete: boolean;
    redacted: boolean;
}
export interface GRPCFinding {
    id: string;
    campaign_id: string;
    schema_id: string;
    method: string;
    created_at: string;
    criterion: { kind: string; status_code?: number; metadata_key?: string; value_digest?: string };
    operator: string;
    field?: string;
    confirmed: boolean;
    runs: number;
    matched: number;
    reproduced?: boolean | null;
    reproduction_calls: number;
    reproduction_stats: GRPCStats;
    evidence_truncated: boolean;
    classification: string;
    redacted: boolean;
}
export interface GRPCObjectMap {
    recording: GRPCRecording;
    campaign: GRPCCampaign;
    finding: GRPCFinding;
}
export type GRPCKind = keyof GRPCObjectMap;
export interface GRPCPage<T> {
    items: T[];
    limit: number;
    offset: number;
    redacted: boolean;
}

// Inline replay credentials are drafts, never browser storage or query keys.
export interface GRPCTLS {
    root_ca_pem?: string;
    client_cert_pem?: string;
    client_key_pem?: string;
}
export interface GRPCConnectionInput {
    target_url: string;
    metadata?: Record<string, string[]>;
    tls?: GRPCTLS;
    timeout_ms?: number;
}
export interface GRPCReplayInput extends GRPCConnectionInput {
    schema_id: string;
    method: string;
    request_json?: string;
    stream?: boolean;
    messages?: { request_json: string }[];
    max_messages?: number;
    max_total_bytes?: number;
    max_response_bytes?: number;
}
export interface GRPCCampaignInput {
    request: GRPCReplayInput;
    recording_id?: string;
    max_tests: number;
    max_rpcs: number;
    duration_sec: number;
    rps: number;
    confirm_runs: number;
    seed?: number;
    operators: string[];
}
export interface GRPCReplayView {
    schema_id: string;
    method: string;
    status_code: number;
    status_name: string;
    duration_ms: number;
    queue_wait_ms: number;
    request_bytes: number;
    response_bytes: number;
    response_decode_error: boolean;
    failure_code?: string;
    stats: GRPCStats;
    redacted: boolean;
    recording_id?: string;
    response_limit: boolean;
    client_streaming: boolean;
    server_streaming: boolean;
    request_messages: number;
    response_messages: number;
}
// A completed cancellation receipt records intent, independently of campaign termination.
export interface GRPCRunControl {
    id: string;
    kind: "grpc";
    resource_id: string;
    run_id: string;
    requested: boolean;
    closed: boolean;
    created_at: string;
}
export interface GRPCOperation {
    id: string;
    kind: string;
    status: string;
    resource_id?: string;
    run_id?: string;
    error_code?: string;
    result?:
        | GRPCReplayView
        | GRPCCampaign
        | GRPCRunControl
        | { schema_id: string; method_count: number; created: boolean }
        | { reproduced: boolean };
    created_at: string;
    updated_at: string;
}
export const grpcOperationActive = (status?: string) => status === "QUEUED" || status === "RUNNING";

// Detail previews are bounded REST projections, never exact replay inputs.
export interface GRPCMessageDetail {
    index: number;
    bytes: number;
    truncated: boolean;
    json?: unknown;
    unavailable?: string;
}
export interface GRPCDetail {
    id: string;
    kind: "recording" | "finding";
    redacted: boolean;
    incomplete: boolean;
    exchange: {
        method: string;
        schema_id: string;
        client_streaming: boolean;
        server_streaming: boolean;
        status_code: number;
        status_message?: string;
        status_details_bytes: number;
        duration_ms: number;
        request_metadata: Record<string, string[]>;
        response_headers: Record<string, string[]>;
        response_trailers: Record<string, string[]>;
        requests: GRPCMessageDetail[];
        responses: GRPCMessageDetail[];
        request_count: number;
        response_count: number;
        truncated: boolean;
    };
}
