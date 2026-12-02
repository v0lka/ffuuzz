import type { CampaignVisualization } from "./visualization";
import type { ControlTrends } from "./trends";
import type { CampaignMLConfig, MLExecutionStats, MLScore } from "./ml";
import type { LLMRootCause } from "./rootCause";

// These wire types and enums come from the backend-owned control API contract.
export type { CampaignStatus, FindingType, FindingStatus, TargetInfo } from "./control-api.generated";
import type * as ControlAPI from "./control-api.generated";

export type ParameterHint = ControlAPI.ParameterHint;

export type RecordedRequestView = Omit<ControlAPI.RequestData, "headers"> & { headers?: Record<string, string[]> };
export type RequestData = RecordedRequestView;

export type RecordedResponseView = Omit<ControlAPI.ResponseData, "headers"> & { headers?: Record<string, string[]> };
export type ResponseData = RecordedResponseView;

export type RecordedExchangeView = Omit<ControlAPI.Exchange, "request" | "response"> & {
    request: RecordedRequestView;
    response: RecordedResponseView;
};
export type Exchange = RecordedExchangeView;

export type RecordingKind = ControlAPI.RecordingKind;
export type AssignableRecordingKind = Exclude<RecordingKind, "unclassified">;
export type RecordingSource = "legacy" | "proxy" | "har" | "openapi" | "crawl" | "json";
export type RecordingSessionView = Omit<ControlAPI.RecordingSession, "entries" | "kind" | "source"> & {
    kind: RecordingKind;
    source: RecordingSource;
    entries?: RecordedExchangeView[];
};
export type RecordingSession = RecordingSessionView;

// Entry previews normalize nil collections while retaining the generated page envelope.
export type RecordingEntryPageView = Omit<ControlAPI.RecordingEntryPage, "items"> & { items: RecordedExchangeView[] };

// JSON imports may omit purpose and provenance; the server assigns their defaults.
export type RecordingImportSession = Omit<RecordingSession, "kind" | "source"> & {
    kind?: RecordingKind;
    source?: RecordingSource;
};

// A saved draft may derive its missing URL from the first selected recording.
export type EditableTargetURL = Partial<ControlAPI.TargetURL>;
export type TargetURL = EditableTargetURL;

export type CampaignLimits = ControlAPI.CampaignLimits;

// Campaigns select bounded preparation; provider addresses and credentials stay on the server.
export type LLMMutationConfig = ControlAPI.LLMMutationConfig;

// Old saved campaigns may omit strategy switches introduced after their creation.
export type LegacyMutationConfig = Partial<ControlAPI.MutationConfig> &
    Pick<ControlAPI.MutationConfig, "path_query" | "headers" | "json_body" | "params" | "sequence" | "intensity">;
export type MutationConfig = LegacyMutationConfig;

export type AnomalyConfig = ControlAPI.AnomalyConfig;

export type TriageConfig = ControlAPI.TriageConfig;

// Saved configurations keep older optional strategy and ML settings editable.
export type EditableCampaignConfig = Omit<ControlAPI.CampaignConfig, "target" | "mutations" | "ml"> & {
    target: EditableTargetURL;
    mutations: LegacyMutationConfig;
    ml?: CampaignMLConfig;
};
export type CampaignConfig = EditableCampaignConfig;
export type CampaignConfigSnapshot = CampaignConfig & Partial<Pick<ControlAPI.CampaignConfigView, "config_revision">>;

export type CampaignProgress = ControlAPI.CampaignProgress;

// Summary cards use the resource metadata; aggregate execution has separate reads.
export type CampaignSummaryView = Omit<ControlAPI.Campaign, "execution">;
export type Campaign = CampaignSummaryView;

export type RecordingSelectionStats = ControlAPI.RecordingSelectionStats;

// Older snapshots can omit counters introduced after their campaign was saved.
type LegacyStatsCounter =
    | "status_code_changes"
    | "response_size_changes"
    | "header_changes"
    | "response_diffs"
    | "connection_errors"
    | "open_redirects"
    | "reflections"
    | "isolation_forest_anomalies"
    | "embedding_anomalies";
export type CampaignStats = Omit<ControlAPI.CampaignStats, LegacyStatsCounter | "execution"> &
    Partial<Pick<ControlAPI.CampaignStats, LegacyStatsCounter>> & {
        execution?: {
            visualization?: CampaignVisualization;
            trends?: ControlTrends;
            ml?: MLExecutionStats;
            requests_sent?: number;
            corpus?: ControlAPI.CorpusStats;
        };
    };

// Detail widgets read this selected subset; other detector diagnostics stay opaque.
export type FindingDetailsView = Pick<
    ControlAPI.FindingDetails,
    | "exchange_index"
    | "baseline_ms"
    | "observed_ms"
    | "timeout_ms"
    | "http_status"
    | "baseline_status"
    | "baseline_size"
    | "observed_size"
    | "size_delta_percent"
    | "baseline_size_stddev"
    | "size_stddevs"
    | "header_name"
    | "header_change"
    | "baseline_header_value"
    | "observed_header_value"
    | "new_json_keys"
    | "json_type_changes"
    | "stack_trace_pattern"
    | "connection_error_kind"
    | "connection_error"
    | "redirect_location"
    | "redirect_input"
    | "reflected_input"
    | "reflection_offset"
> & { ml?: MLScore };
export type FindingDetails = FindingDetailsView;

// Historical model output may contain severity labels outside today's enum.
export type FindingAnalysisView = Omit<ControlAPI.LLMAnalysis, "severity" | "root_cause"> & {
    severity: string;
    root_cause?: LLMRootCause;
};
export type LLMAnalysis = FindingAnalysisView;

export type FindingHumanReview = Omit<ControlAPI.FindingReviewSummary, "label" | "priority"> & {
    label: "true_positive" | "false_positive" | "unknown";
    priority?: 0 | 1 | 2 | 3;
};

// Historical findings keep open labels, optional scores and the UI's details projection.
export type Finding = Omit<
    ControlAPI.Finding,
    | "details"
    | "llm_analysis"
    | "severity"
    | "owasp_category"
    | "reproducibility"
    | "regex_patterns"
    | "reproduce_runs"
    | "human_review"
> & {
    severity?: string;
    owasp_category?: string;
    reproducibility?: ControlAPI.Finding["reproducibility"];
    details: FindingDetails;
    llm_analysis?: LLMAnalysis;
    human_review?: FindingHumanReview;
};

export type FailureCriterion = ControlAPI.FailureCriterion;

export type LegacyRecordingSnapshot = Partial<RecordingSession>;

// Historical artifact files can omit envelope fields and recording metadata.
export interface SparseReproductionArtifactView {
    run_id?: string;
    schema_version?: number;
    ml_score?: MLScore;
    matched_exchange_index?: number;
    timeout_control_session?: LegacyRecordingSnapshot;
    server_error_control_session?: LegacyRecordingSnapshot;
    formal_control_session?: LegacyRecordingSnapshot;
    sequence_criterion?: { control_index: number };
    minimization?: {
        info?: { changed: boolean; kept_original_indices?: number[] };
        original_session?: LegacyRecordingSnapshot;
        original_control_session?: LegacyRecordingSnapshot;
        original_matched_exchange_index: number;
        originals_omitted?: boolean;
    };
    finding_id?: string;
    campaign_id?: string;
    target?: TargetURL;
    failure_criterion?: FailureCriterion;
    session?: LegacyRecordingSnapshot;
    // Version 2 stores exact int64 decimals as strings; untouched legacy JSON may use numbers.
    mutation_seed?: string | number;
    mutation_ops?: string[];
}
export type ArtifactPayload = SparseReproductionArtifactView;

export type APIError = ControlAPI.APIError;

export type ImportResult = ControlAPI.ImportResult;

// Evidence is a redacted projection, independent of the formal finding status.
export type EvidenceBody = ControlAPI.EvidenceBody;
export type EvidenceRequest = ControlAPI.EvidenceRequest;
export type EvidenceSample = ControlAPI.EvidenceSample;

// Earlier evidence responses may include their observed byte count.
export type LegacyEvidenceResponseView = ControlAPI.EvidenceResponse & { observed_bytes?: number };
export type EvidenceResponse = LegacyEvidenceResponseView;
export type FindingEvidenceView = Omit<
    ControlAPI.FindingEvidence,
    "ml_score" | "candidate_response" | "original_candidate_response"
> & {
    ml_score?: MLScore;
    candidate_response?: LegacyEvidenceResponseView;
    original_candidate_response?: LegacyEvidenceResponseView;
};
export type FindingEvidence = FindingEvidenceView;

export type CURLExport = ControlAPI.CurlExport;

// Campaign reports are complete snapshots; findings exports are bounded batches.
export type ReportFormat = "json" | "csv" | "markdown" | "html" | "pdf";
export type ReportPreset = "full" | "executive" | "technical";
export type ReportSection = "summary" | "findings" | "reproduction" | "evidence";
export type ReportArtifactMode = "none" | "redacted" | "raw";
export interface CampaignReportOptions {
    format: ReportFormat;
    preset: ReportPreset;
    sections: ReportSection[];
    artifact_mode?: ReportArtifactMode;
    title?: string;
    author?: string;
    section_titles?: Partial<Record<ReportSection, string>>;
}
export type FindingsExportFilter = {
    campaign_id?: string;
    type?: string;
    status?: string;
    since?: string;
    severity?: string;
    review_label?: string;
    review_priority?: string;
};
export type FindingListParams = FindingsExportFilter & {
    limit?: number;
    offset?: number;
};
export interface FindingsExport {
    format: Exclude<ReportFormat, "pdf">;
    mime_type: string;
    content: string;
    encoding?: string;
    redacted: boolean;
    next_offset?: number;
    partial?: boolean;
}

export type ReproduceResponse = ControlAPI.ReproductionAcceptedView;

export interface HealthResponse {
    status: string;
    db: string;
    version?: string;
    time: string;
}

export interface CreateCampaignRequest {
    name: string;
    recording_ids: string[];
    config: CampaignConfig;
}

export interface UpdateCampaignRequest {
    name?: string;
    recording_ids?: string[];
    config?: CampaignConfig;
    expected_config_revision?: string;
    expected_recording_revision?: string;
}

// Tree widgets normalize nil child lists to empty arrays.
export type RecordingPathView = Omit<ControlAPI.RecordingPath, "children"> & { children: RecordingPathView[] };
export type TreePathNode = RecordingPathView;

export type RecordingOriginView = Omit<ControlAPI.RecordingOrigin, "paths"> & { paths: RecordingPathView[] };
export type TreeOrigin = RecordingOriginView;

// Page counts describe only that page's endpoint groups, before UI merging.
export type RecordingTreePageView = Omit<ControlAPI.RecordingTreePage, "items" | "counts_scope"> & {
    items: TreeOrigin[];
    next_offset?: number;
    counts_scope: "page";
};

export type DeleteByPrefixResponse = ControlAPI.DeletedRecordingsView;

export type AddRecordingsResponse = ControlAPI.AddedRecordingsView;

// --- Application configuration types (mirrors internal/config/config.go) ---

export type TLSConfigResponse = ControlAPI.TLSView;

export type CertCacheConfigResponse = ControlAPI.CertCacheView;

// Older saved configurations can omit response_format; keep that read compatibility.
export type LLMConfigResponse = Omit<ControlAPI.LLMView, "response_format" | "mode" | "managed_model"> & {
    response_format?: string;
    mode?: string;
    managed_model?: string;
};
export type ConfigResponse = Omit<ControlAPI.ConfigResponse, "llm"> & { llm: LLMConfigResponse };

// The editor submits partial patches; omitted fields preserve the stored value.
export type ConfigUpdateRequest = Partial<
    Omit<ConfigResponse, "revision" | "runtime" | "tls" | "cert_cache" | "llm">
> & {
    expected_revision?: string;
    tls?: Partial<TLSConfigResponse>;
    runtime?: Partial<ConfigResponse["runtime"]>;
    cert_cache?: Partial<CertCacheConfigResponse>;
    llm?: Partial<LLMConfigResponse>;
};
export type { RuntimeField, RuntimeSettings, SettingSource } from "./control-api.generated";

export type ConfigSaveResponse = ControlAPI.MessageView;

export type FieldError = ControlAPI.FieldError;

export type ConfigValidationError = ControlAPI.APIError;

export interface MutationCategory {
    id: string;
    label: string;
    enabled_field: keyof MutationConfig | "llm.enabled";
    operators_field?: keyof MutationConfig;
    operators: { name: string; requires?: (keyof MutationConfig)[] }[];
    default_operators: string[];
    inference_operators?: string[];
    exploration_operators?: string[];
}
export interface MutationCatalog {
    categories: MutationCategory[];
}

// Public profile metadata intentionally excludes endpoints and credentials.
export type LLMBackend = ControlAPI.LLMBackendInfo;
