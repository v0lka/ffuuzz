import { readReproductionResult, validReproductionResult } from "./reproduction";
import {
    anomalyConfigFields,
    campaignStatusValues,
    certCacheFields,
    configResponseFields,
    crawlJobFields,
    findingStatusValues,
    findingTypeValues,
    llmAnalysisFields,
    llmViewFields,
    settingSourceValues,
} from "@/types/control-api.generated";
import type {
    ArtifactPayload,
    Campaign,
    CampaignConfig,
    CampaignConfigSnapshot,
    CampaignStats,
    ConfigResponse,
    CURLExport,
    Finding,
    FindingEvidence,
    FindingsExport,
    HealthResponse,
    MutationCatalog,
    RecordingEntryPageView,
    RecordingSession,
    RecordingTreePageView,
    RuntimeSettings,
    TreePathNode,
} from "@/types/api";
import type { TimelineResponse, VisualizationResponse } from "@/types/visualization";
import type { CrawlJob } from "@/types/crawl";
import { rootCauseCategoryLabels } from "@/types/rootCause";
import {
    array,
    arrayOrEmpty,
    lazy,
    boolean,
    decoder,
    fields,
    finite,
    integer,
    isObject,
    keyOf,
    nonempty,
    nonnegative,
    nullable,
    object,
    oneOf,
    optional,
    record,
    refine,
    text,
    timestamp,
    type Check,
} from "./validation";

// Existing enums and nested public fields are checked without rejecting new keys.
export const campaignStatus = oneOf(...campaignStatusValues);
export const findingType = oneOf(...findingTypeValues);
const findingStatus = oneOf(...findingStatusValues);
const strings = array(text),
    headers = record(arrayOrEmpty(text));
const target = object({ scheme: text, host: text, port: integer, path: text });
const parameterHint = object({
    name: text,
    location: text,
    ...fields(
        "json_pointer type format original_value path_template path_style serialized_value content_type",
        optional(text),
    ),
    required: optional(boolean),
    ...fields("minimum maximum min_length max_length", optional(finite)),
    enum: optional(strings),
});
const exchange = object({
    request_id: text,
    started_at: timestamp,
    duration_ms: nonnegative,
    request: object({
        http1_framing: optional(text),
        method: text,
        path: text,
        query: optional(text),
        force_query: optional(boolean),
        headers: optional(nullable(headers)),
        body_b64: optional(text),
        body_truncated: boolean,
        schema_hints: optional(array(parameterHint)),
    }),
    response: object({
        status: integer,
        headers: optional(nullable(headers)),
        body_b64: optional(text),
        body_truncated: boolean,
    }),
});
export const recordingKind = oneOf("independent", "scenario", "unclassified");
export const recordingSource = oneOf("legacy", "proxy", "har", "openapi", "crawl", "json");
export const recording = object({
    id: nonempty,
    schema_version: integer,
    created_at: timestamp,
    kind: recordingKind,
    source: recordingSource,
    target,
    entries: optional(nullable(array(exchange))),
    entry_count: optional(integer),
});
export const campaign = object({
    active_run_id: optional(nonempty),
    id: nonempty,
    name: text,
    status: campaignStatus,
    created_at: timestamp,
    updated_at: timestamp,
    started_at: optional(timestamp),
    finished_at: optional(timestamp),
    recording_ids: optional(nullable(strings)),
    recording_revision: optional(nonempty),
    config_revision: optional(refine(text, (value) => /^[a-f0-9]{64}$/.test(value))),
    progress: optional(object({ tests_done: integer, findings_total: integer })),
});
const mutationFields = {
    ...fields("path_query headers json_body params sequence", boolean),
    intensity: finite,
    ...fields(
        "primitive_body schema_aware combine_mutations allow_malformed_headers allow_malformed_uri allow_malformed_json allow_malformed_multipart allow_malformed_encoding xml_body multipart_body graphql auth cors encoding grammar dependency_inference state_machine",
        optional(boolean),
    ),
    ...fields(
        "max_url_len max_header_len max_sequence_len max_body_len graphql_max_depth graphql_max_aliases graphql_max_batch",
        optional(finite),
    ),
    ...fields("grammar_bnf grammar_start xml_xxe_uri auth_hmac_key auth_confusion_key", optional(text)),
    ...fields(
        "uri_operators header_operators json_operators param_operators primitive_operators sequence_operators xml_operators multipart_operators graphql_operators auth_operators cors_operators encoding_operators grammar_operators",
        optional(nullable(strings)),
    ),
    header_dictionary: optional(nullable(headers)),
    header_endpoint_dictionary: optional(nullable(record(headers))),
    llm: optional(object({ enabled: boolean, ...fields("max_targets max_payloads timeout_sec", optional(finite)) })),
    state_machine_limits: optional(object(fields("max_models max_states max_transitions max_depth", optional(finite)))),
};
const mutation = object(mutationFields);
// Saved configurations keep legacy numeric values and null-list normalization editable.
const anomaly = object({
    ...anomalyConfigFields,
    ...fields("latency_min_ms latency_min_delta_ms response_size_min_delta", optional(finite)),
    ...fields("regex_patterns diff_ignore_json_paths", optional(nullable(strings))),
    ...fields("status_code_whitelist status_code_blacklist", optional(nullable(array(integer)))),
});
const mlConfig = object({
    isolation_forest: optional(
        object({ enabled: optional(boolean), ...fields("training_samples threshold seed", optional(finite)) }),
    ),
    embeddings: optional(object({ enabled: optional(boolean), threshold: optional(finite) })),
    max_control_requests: optional(finite),
});
const campaignConfigFields = {
    reproducibility: optional(object({ retain_inputs: boolean, retention_hours: optional(finite) })),
    target: object({ base_url: optional(text) }),
    llm_backend: optional(text),
    limits: object({
        ...fields("workers rps max_tests duration_sec req_timeout_ms", finite),
        ...fields("min_tests_per_endpoint sequence_share", optional(finite)),
        endpoint_weights: optional(
            nullable(
                array(
                    object({
                        path: text,
                        method: optional(text),
                        weight: optional(finite),
                        disabled: optional(boolean),
                    }),
                ),
            ),
        ),
    }),
    baseline: optional(object({ max_age_seconds: optional(finite) })),
    extraction_rules: optional(
        nullable(array(object({ name: text, regex: text, source: text, header: optional(text) }))),
    ),
    mutations: mutation,
    anomaly,
    triage: object({ confirm_runs: finite, enable_minimization: boolean }),
    ml: optional(mlConfig),
};
export const campaignConfig = object(campaignConfigFields);

// REST snapshots and live frames use the exact same statistics validator.
export const visualization = object({
    ...fields(
        "version tests_total findings_total requests_sent request_errors latency_samples latency_sum_ms",
        integer,
    ),
    ...fields("available history_truncated endpoints_truncated", boolean),
    ...fields("run_started_at updated_at", timestamp),
    points: nullable(
        array(
            object({
                at: timestamp,
                interval_seconds: nonnegative,
                ...fields("tests_total findings_total requests_sent", integer),
                ...fields("tests_per_sec findings_per_sec", nonnegative),
            }),
        ),
    ),
    latency: nullable(array(object({ label: text, upper_bound_ms: optional(nonnegative), count: integer }))),
    status_codes: nullable(array(object({ status: integer, count: integer }))),
    endpoints: nullable(
        array(
            object({ method: text, path: text, ...fields("requests_sent mutations_applied findings errors", integer) }),
        ),
    ),
});
const trends = object({
    enabled: boolean,
    method: oneOf("ewma"),
    alpha: finite,
    ...fields("warmup epoch observations ignored dropped_scopes signals recoveries", integer),
    scopes: nullable(
        array(
            object({
                scope: text,
                samples: integer,
                phase: oneOf("warming", "monitoring", "unavailable"),
                ...fields(
                    "baseline_ms baseline_stddev_ms baseline_error_rate latency_ewma_ms error_ewma latency_limit_ms error_limit",
                    finite,
                ),
                latency_active: boolean,
                errors_active: boolean,
            }),
        ),
    ),
});
const detectorStats = object({
    evaluated: integer,
    anomalies: integer,
    states: record(integer),
    last_state: text,
    last_reason_code: optional(text),
});
const mlStats = object({
    enabled: boolean,
    ...fields("control_requests cache_hits fits", integer),
    isolation_forest: detectorStats,
    embeddings: detectorStats,
});
export const stats = object({
    campaign_id: nonempty,
    run_id: optional(nonempty),
    status: campaignStatus,
    ...fields("tests_total timeouts server_errors latency_regressions regex_matches", integer),
    tests_per_sec: nonnegative,
    ...fields(
        "status_code_changes response_size_changes header_changes response_diffs connection_errors open_redirects reflections isolation_forest_anomalies embedding_anomalies",
        optional(integer),
    ),
    // Selection metadata describes the current campaign, independently of the sealed run corpus and traffic.
    last_activity_at: timestamp,
    recording_selection: object({ available: boolean, ...fields("selected found exchanges", integer) }),
    notifications: optional(object({ critical_count: integer, latest_critical_id: optional(text) })),
    execution: optional(
        object({
            visualization: optional(visualization),
            trends: optional(trends),
            ml: optional(mlStats),
            requests_sent: optional(integer),
            corpus: optional(
                object({
                    available: boolean,
                    closed: boolean,
                    ...fields(
                        "sessions exchanges snapshot_bytes cache_limit_bytes cached_bytes peak_cached_bytes cached_sessions loads cache_hits waits",
                        integer,
                    ),
                }),
            ),
        }),
    ),
});
export const readCampaignStats = decoder<CampaignStats>("campaign statistics", stats);

// Finding details can grow independently; every known field used by the UI is checked.
const mlScore = object({
    detector: oneOf("isolation_forest", "embeddings"),
    state: text,
    ...fields("reason_code model model_digest", optional(text)),
    score: optional(finite),
    threshold: finite,
    algorithm_version: text,
    feature_schema_version: integer,
    seed: finite,
    samples: integer,
    ...fields("scope_sha256 input_sha256", text),
    ...fields("measured_at expires_at", timestamp),
    dimension: optional(integer),
    limitations: arrayOrEmpty(text),
});
const rootCause = object({
    schema_version: oneOf(1),
    advisory: oneOf(true),
    state: oneOf("hypothesis", "insufficient_evidence"),
    category: keyOf(rootCauseCategoryLabels),
    confidence: finite,
    summary: text,
    evidence: array(object({ source: text, marker: text })),
    limitations: strings,
});
// Scalar wire checks are generated; historical severity and root-cause policy stay explicit.
export const analysis = object({ ...llmAnalysisFields, severity: text, root_cause: optional(rootCause) });
const findingDetails = object({
    ml: optional(mlScore),
    ...fields(
        "exchange_index baseline_ms observed_ms timeout_ms http_status baseline_status baseline_size observed_size size_delta_percent baseline_size_stddev size_stddevs reflection_offset",
        optional(finite),
    ),
    ...fields(
        "header_name header_change baseline_header_value observed_header_value stack_trace_pattern connection_error_kind connection_error redirect_location redirect_input reflected_input",
        optional(text),
    ),
    new_json_keys: optional(strings),
    json_type_changes: optional(strings),
});
// Only the latest public review fields are retained. A missing summary remains
// distinct from an explicit unknown label; zero is a real assigned priority.
const humanReview = Object.assign(
    refine(
        object({
            revision: integer,
            label: oneOf("true_positive", "false_positive", "unknown"),
            priority: optional(nullable(oneOf(0, 1, 2, 3))),
        }),
        (value) =>
            value.revision > 0 &&
            value.revision <= 1_000_000_000 &&
            (value.priority === undefined || value.label !== "unknown"),
    ),
    {
        normalize: (value: unknown) =>
            isObject(value)
                ? {
                      revision: value.revision,
                      label: value.label,
                      ...(value.priority === undefined || value.priority === null ? {} : { priority: value.priority }),
                  }
                : value,
    },
);
export const finding = object({
    run_id: optional(nonempty),
    reproduce_attempt_id: optional(nonempty),
    reproduce_result: optional(validReproductionResult),
    id: nonempty,
    campaign_id: nonempty,
    type: findingType,
    status: findingStatus,
    signature: text,
    created_at: timestamp,
    confirmed_at: optional(timestamp),
    method: text,
    endpoint: text,
    details: findingDetails,
    minimized: boolean,
    ...fields(
        "severity owasp_category group_id seed_recording_id artifact_id reproduce_status reproduce_enqueued_at mutation_type mutation_payload",
        optional(text),
    ),
    reproducibility: optional(finite),
    mutation_ops: optional(nullable(strings)),
    llm_analysis: optional(analysis),
    human_review: optional(nullable(humanReview)),
});
const evidenceBody = object({
    state: text,
    captured_bytes: integer,
    truncated: boolean,
    json_shape: optional(text),
    diagnostics: optional(nullable(strings)),
});
const evidenceRequest = object({
    source: text,
    ...fields("exchange_index path_segments query_parameters", integer),
    method: text,
    header_names: nullable(strings),
    body: evidenceBody,
});
const evidenceResponse = {
    source: text,
    status: integer,
    duration_ms: nonnegative,
    body: evidenceBody,
    observed_bytes: optional(integer),
    header_count: optional(integer),
    content_type: optional(text),
};
const evidence = object({
    schema_version: integer,
    finding_id: nonempty,
    campaign_id: optional(text),
    artifact_id: optional(text),
    finding_type: findingType,
    state: text,
    limitations: nullable(strings),
    candidate_request: optional(evidenceRequest),
    original_request: optional(evidenceRequest),
    candidate_response: optional(object({ ...evidenceResponse, exchange_index: integer })),
    original_candidate_response: optional(object({ ...evidenceResponse, exchange_index: integer })),
    samples: nullable(
        array(
            object({
                ...evidenceResponse,
                status: optional(integer),
                run: integer,
                role: text,
                outcome: text,
                response_complete: optional(boolean),
            }),
        ),
    ),
    ml_score: optional(mlScore),
});

// Invalid saved settings remain editable: validate representation, not policy or ranges.
const config = object({
    ...configResponseFields,
    revision: nonempty,
    ...fields("workers rps max_body_bytes", finite),
    cert_cache: object({ ...certCacheFields, max_entries: finite }),
    llm: object({
        ...llmViewFields,
        max_tokens: finite,
        response_format: optional(text),
        mode: optional(text),
        managed_model: optional(text),
    }),
});
const treePath: Check<TreePathNode> = lazy(() =>
    object({ segment: text, full_path: text, recording_count: integer, children: arrayOrEmpty(treePath) }),
);
export const treeOrigin = object({
    origin: text,
    scheme: text,
    host: text,
    port: integer,
    recording_count: integer,
    paths: arrayOrEmpty(treePath),
});
export const readRecording = decoder<RecordingSession>("recording", recording);
// Each preview page retains literal body bytes and the server's truncation flags.
export const readRecordingEntryPage = decoder<RecordingEntryPageView>(
    "recording entry page",
    object({
        recording_id: nonempty,
        items: arrayOrEmpty(exchange),
        offset: integer,
        next_offset: optional(integer),
        max_body_bytes: integer,
    }),
);
export const readCampaign = decoder<Campaign>("campaign", campaign);
export const readCampaignConfig = decoder<CampaignConfig>("campaign configuration", campaignConfig);
export const readCampaignConfigSnapshot = decoder<CampaignConfigSnapshot>(
    "campaign configuration",
    object({ ...campaignConfigFields, config_revision: optional(nonempty) }),
);
const decodeFinding = decoder<Finding>("finding", finding);
export const readFinding = (value: unknown): Finding => {
    const row = decodeFinding(value);
    return row.reproduce_result ? { ...row, reproduce_result: readReproductionResult(row.reproduce_result) } : row;
};
export const readEvidence = decoder<FindingEvidence>("finding evidence", evidence);
export const readConfig = decoder<ConfigResponse>("configuration", config);
export const readHealth = decoder<HealthResponse>(
    "health",
    object({ status: text, db: text, time: timestamp, version: optional(text) }),
);
export const readCURL = decoder<CURLExport>(
    "cURL export",
    object({
        request_id: text,
        shell: text,
        command: text,
        limitations: optional(nullable(strings)),
        files: optional(array(object({ name: text, content_b64: text }))),
    }),
);
export const readVisualization = decoder<VisualizationResponse>(
    "visualization",
    object({ campaign_id: nonempty, status: campaignStatus, visualization }),
);
export const readTimeline = decoder<TimelineResponse>(
    "timeline",
    object({
        campaign_id: nonempty,
        limit: integer,
        offset: integer,
        items: array(
            object({
                id: nonempty,
                created_at: timestamp,
                type: findingType,
                status: findingStatus,
                method: text,
                endpoint: text,
                severity: optional(text),
                mutation_type: optional(text),
            }),
        ),
    }),
);
export const readCrawl = decoder<CrawlJob>(
    "crawl job",
    object({
        ...crawlJobFields,
        id: nonempty,
        mode: oneOf("http", "browser"),
        stats: object(fields("discovered visited requests recorded skipped errors", integer)),
    }),
);
export const readCatalog = decoder<MutationCatalog>(
    "mutation catalog",
    object({
        categories: array(
            object({
                id: nonempty,
                label: text,
                enabled_field: (value): value is keyof typeof mutationFields | "llm.enabled" =>
                    value === "llm.enabled" || keyOf(mutationFields)(value),
                operators_field: optional(keyOf(mutationFields)),
                operators: array(object({ name: nonempty, requires: optional(array(keyOf(mutationFields))) })),
                default_operators: strings,
                inference_operators: optional(strings),
                exploration_operators: optional(strings),
            }),
        ),
    }),
);
export const readDashboard = decoder<{
    recordings: number;
    campaigns: number;
    active_campaigns: number;
    findings: number;
    source?: "materialized_view";
    as_of?: string;
}>(
    "dashboard summary",
    object({
        ...fields("recordings campaigns active_campaigns findings", integer),
        source: optional(oneOf("materialized_view")),
        as_of: optional(timestamp),
    }),
);

// Match resource identities as well as shape before storing a detail response.
export function matching<T>(read: (value: unknown) => T, key: keyof T, id: string): (value: unknown) => T {
    return (value) => {
        const result = read(value);
        if (!isObject(result) || result[key as string] !== id)
            throw new Error("The returned resource does not match the selected identity.");
        return result;
    };
}
export const readTreePage = decoder<RecordingTreePageView>(
    "recording tree page",
    object({ items: arrayOrEmpty(treeOrigin), next_offset: optional(integer), counts_scope: oneOf("page") }),
);

// Legacy artifact snapshots can be sparse; validate every supplied public field.
const legacyRecording = object({
    id: optional(text),
    schema_version: optional(integer),
    created_at: optional(timestamp),
    kind: optional(recordingKind),
    source: optional(recordingSource),
    target: optional(target),
    entries: optional(nullable(array(exchange))),
    entry_count: optional(integer),
});
export const readArtifact = decoder<ArtifactPayload>(
    "finding artifact",
    object({
        run_id: optional(nonempty),
        schema_version: optional(integer),
        finding_id: optional(text),
        campaign_id: optional(text),
        target: optional(object({ base_url: optional(text) })),
        failure_criterion: optional(object({ type: findingType, timeout_ms: optional(finite) })),
        session: optional(legacyRecording),
        mutation_seed: optional((value) => text(value) || finite(value)),
        mutation_ops: optional(nullable(strings)),
        ml_score: optional(mlScore),
        matched_exchange_index: optional(integer),
        timeout_control_session: optional(legacyRecording),
        server_error_control_session: optional(legacyRecording),
        formal_control_session: optional(legacyRecording),
        sequence_criterion: optional(object({ control_index: integer })),
        minimization: optional(
            object({
                original_matched_exchange_index: integer,
                originals_omitted: optional(boolean),
                original_session: optional(legacyRecording),
                original_control_session: optional(legacyRecording),
                info: optional(object({ changed: boolean, kept_original_indices: optional(array(integer)) })),
            }),
        ),
    }),
);

// Startup metadata never supplies values for the editable file configuration.
export const readRuntimeSettings = decoder<RuntimeSettings>(
    "runtime settings",
    object({
        fields: nullable(
            record(
                object({
                    effective: text,
                    source: oneOf(...settingSourceValues),
                    fallback: optional(boolean),
                    redacted: optional(boolean),
                }),
            ),
        ),
        restart_required: oneOf(true),
    }),
);

export const readFindingsExport = decoder<FindingsExport>(
    "findings export",
    object({
        format: oneOf("json", "csv", "markdown", "html"),
        mime_type: text,
        content: text,
        encoding: optional(text),
        redacted: boolean,
        next_offset: optional(integer),
        partial: optional(boolean),
    }),
);
