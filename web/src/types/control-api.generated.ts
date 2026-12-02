// Generated from specs/contracts/control-api.openapi.json. Do not edit by hand.
// Regenerate: node scripts/control-api.mjs; verify: node scripts/control-api.mjs --check.

export type APIError = {
    "error": string;
    "fields"?: Array<FieldError>;
    "message": string;
    "request_id": string;
};

export type AdaptiveRateStats = {
    "ceiling_rps": number;
    "control_samples": number;
    "current_rps": number;
    "enabled": boolean;
    "last_reason"?: string;
    "overload_signals": number;
    "pause_until"?: string;
    "recoveries": number;
    "reductions": number;
};

export type AddRecordingsRequest = {
    "host": string;
    "path_prefix": string;
    "port": number;
    "scheme": string;
};

export type AddedRecordingsView = {
    "added": number;
};

export type AnalysisBatchInput = {
    "finding_ids"?: Array<string>;
    "mode": string;
};

export type AnalysisJob = {
    "campaign_id": string;
    "cancel_requested": boolean;
    "cancelled": number;
    "created_at": string;
    "deadline_at": string;
    "error_code"?: string;
    "failed": number;
    "finished_at"?: string;
    "interrupted": number;
    "job_id": string;
    "mode": string;
    "model_requested": string;
    "queued": number;
    "retry_of"?: string;
    "running": number;
    "skipped": number;
    "status": string;
    "succeeded": number;
    "total": number;
    "updated_at": string;
};

export type AnalysisJobItem = {
    "analysis_id"?: string;
    "error_code"?: string;
    "finding_id": string;
    "job_id": string;
    "ordinal": number;
    "outcome_unknown": boolean;
    "status": string;
    "updated_at": string;
};

export type AnalysisProgressView = {
    "analyzed": number;
    "job": AnalysisJob | null;
    "running": boolean;
    "total": number;
};

export type AnalysisRun = {
    "analysis"?: LLMAnalysis;
    "batch_job_id"?: string;
    "batch_ordinal"?: number;
    "completed_at"?: string;
    "error_code"?: string;
    "evidence_schema_version": number;
    "finding_id": string;
    "id": string;
    "input"?: unknown;
    "input_sha256": string;
    "model_requested": string;
    "model_used"?: string;
    "prompt_version": string;
    "started_at": string;
    "status": string;
};

export type AnomalyConfig = {
    "detect_5xx": boolean;
    "detect_connection_resets": boolean;
    "detect_diff": boolean;
    "detect_header_changes": boolean;
    "detect_redirects": boolean;
    "detect_reflections": boolean;
    "detect_response_size": boolean;
    "detect_status_code_changes": boolean;
    "diff_ignore_json_paths"?: Array<string>;
    "latency_min_delta_ms"?: number;
    "latency_min_ms"?: number;
    "latency_multiplier": number;
    "reflection_marker"?: string;
    "regex_patterns"?: Array<string>;
    "response_size_min_delta"?: number;
    "response_size_percent"?: number;
    "response_size_stddev"?: number;
    "status_code_blacklist"?: Array<number>;
    "status_code_whitelist"?: Array<number>;
};

export type ArtifactPipelineStats = {
    "accepted": number;
    "available": boolean;
    "batches": number;
    "closed": boolean;
    "failed": number;
    "limit_bytes": number;
    "limit_files": number;
    "peak_batch": number;
    "peak_pending": number;
    "peak_pending_bytes": number;
    "pending": number;
    "pending_bytes": number;
    "published": number;
    "rejected": number;
    "waits": number;
};

export type AttemptResult = {
    "completed_runs": number;
    "completion_reason": string;
    "detector_reason"?: string;
    "error_code"?: string;
    "healthy_controls": number;
    "matched_runs": number;
    "runs": number;
    "samples"?: Array<AttemptSample>;
    "verdict": string;
};

export type AttemptSample = {
    "body_sha256"?: string;
    "http_status"?: number;
    "matched"?: boolean;
    "observed_ms": number;
    "outcome": string;
    "role": string;
    "run": number;
};

export const attemptStateValues = ["reserved","running","unknown","completed","failed","cancelled","interrupted"] as const;
export type AttemptState = typeof attemptStateValues[number];

export type AutopilotAnswerRequest = {
    "expected_revision": number;
    "question_id": string;
    "text": string;
};

export type AutopilotCommandResult = {
    "accepted": boolean;
    "journaled": boolean;
    "receipt"?: AutopilotReceipt;
    "turn"?: AutopilotTurn;
};

export type AutopilotConfigureRequest = {
    "expected_revision": number;
    "recording_ids": Array<string> | null;
    "scope": AutopilotScope;
};

export type AutopilotContinuationOption = {
    "affected_steps": number;
    "answer_ids": Array<string> | null;
    "blocker": string;
    "delegation_id": string;
    "question_ids": Array<string> | null;
    "ready": boolean;
    "requires_effects_acknowledgement": boolean;
};

export type AutopilotContinueRequest = {
    "acknowledge_previous_effects": boolean;
    "answer_ids": Array<string> | null;
    "delegation_id": string;
    "expected_revision": number;
};

export type AutopilotCreateRequest = {
    "backend_id": string;
    "goal": string;
    "limits": Limits;
    "planning_mode"?: PlanningMode;
};

export type AutopilotCredential = {
    "destinations": Array<string> | null;
    "headers": Array<string> | null;
    "ref": string;
};

export type AutopilotDelegation = {
    "cleanup_pending": boolean;
    "failure"?: RoleFailure;
    "id": string;
    "plan_version": number;
    "result"?: RoleResult;
    "status": string;
    "step_id": string;
};

export type AutopilotExecution = {
    "failure"?: AutopilotExecutionFailure;
    "instance_id": string;
    "phase": WorkspaceExecutionPhase;
    "recovery"?: AutopilotRecovery;
    "revision": number;
    "state": WorkspaceExecutionState;
};

export type AutopilotExecutionFailure = {
    "code": string;
    "message": string;
};

export type AutopilotManifestView = {
    "findings": Array<ReportFinding> | null;
    "limit": number;
    "offset": number;
    "total": number;
};

export type AutopilotMessageRequest = {
    "expected_revision": number;
    "text": string;
};

export type AutopilotObservation = {
    "events": Array<Event> | null;
    "reset": boolean;
    "snapshot": AutopilotSnapshot;
    "watermark": number;
};

export type AutopilotPlan = {
    "constraints_ref": string;
    "steps": Array<AutopilotStep> | null;
    "version": number;
};

export type AutopilotReceipt = {
    "entity_id": string;
    "kind": string;
    "revision": number;
    "seq": number;
    "task_id": string;
};

export type AutopilotRecovery = {
    "start_ref": string;
};

export type AutopilotResumeRequest = {
    "execution_revision": number;
    "expected_revision": number;
    "instance_id": string;
    "start_ref": string;
};

export type AutopilotScope = {
    "allow_fuzzing": boolean;
    "allow_reproduction": boolean;
    "credentials": Array<AutopilotCredential> | null;
    "redirects": string;
    "targets": Array<AutopilotTarget> | null;
};

export type AutopilotSnapshot = {
    "attempt_refs": Array<string> | null;
    "budget_revision": number;
    "delegations": Array<AutopilotDelegation> | null;
    "events": Array<Event> | null;
    "execution"?: AutopilotExecution;
    "messages": Array<Message> | null;
    "plans": Array<AutopilotPlan> | null;
    "resources": Array<Resource> | null;
    "scope"?: AutopilotScope;
    "steps": Array<AutopilotStep> | null;
    "stop_requested": boolean;
    "task": AutopilotTask;
    "turns": Array<AutopilotTurn> | null;
    "watermark": number;
};

export type AutopilotStartRequest = {
    "constraints_ref": string;
    "expected_revision": number;
    "plan_version": number;
};

export type AutopilotStep = {
    "continuation"?: AutopilotContinuationOption;
    "continued_by_step_id"?: string;
    "depends_on": Array<string> | null;
    "id": string;
    "objective": string;
    "required": boolean;
    "role": string;
    "status": string;
};

export type AutopilotTarget = {
    "allow_paths": Array<string> | null;
    "exclude_paths": Array<string> | null;
    "methods": Array<string> | null;
    "origin": string;
};

export type AutopilotTask = {
    "approved_constraints_ref": string;
    "backend_id": string;
    "constraints_ref": string;
    "created_at": string;
    "deadline_at": string;
    "goal": string;
    "goal_version": number;
    "id": string;
    "input_refs": Array<string> | null;
    "limits": Limits;
    "plan_version": number;
    "planning_mode"?: PlanningMode;
    "report_ref": string;
    "revision": number;
    "started_at": string;
    "state": State;
    "updated_at": string;
    "usage": Usage;
};

export type AutopilotTurn = {
    "failure"?: RoleFailure;
    "finished_at": string;
    "id": string;
    "reply": string;
    "started_at": string;
    "status": string;
};

export type BaselineComparison = {
    "latency_ms": BaselineMetricComparison;
    "observed_status": number;
    "response_size": BaselineMetricComparison;
    "sample_count": number;
    "statistics_version": number;
    "status_count": number;
    "status_distribution": Array<BaselineStatusFrequency> | null;
    "status_fraction": number;
};

export type BaselineConfig = {
    "max_age_seconds"?: number;
};

export type BaselineMetric = {
    "max": number;
    "mean": number;
    "min": number;
    "p50": number;
    "p90"?: number;
    "p99"?: number;
    "stddev": number;
};

export type BaselineMetricComparison = {
    "baseline": BaselineMetric;
    "observed": number;
    "z_score"?: number;
    "z_score_unavailable"?: string;
};

export type BaselineStatusFrequency = {
    "count": number;
    "status_code": number;
};

export type BaselineView = {
    "body_sha256"?: Array<string>;
    "campaign_id": string;
    "context_hash": string;
    "current": boolean;
    "current_reason"?: string;
    "endpoint": string;
    "expires_at": string;
    "headers"?: Record<string, Array<string> | null>;
    "json_shapes"?: Array<Record<string, string> | null>;
    "latency_ms"?: BaselineMetric;
    "measured_at": string;
    "method": string;
    "prefix_length": number;
    "quality": string;
    "reasons"?: Array<string>;
    "recording_id": string;
    "request_key": string;
    "response_size"?: BaselineMetric;
    "sample_count": number;
    "schema_version": number;
    "source": string;
    "statistics_version"?: number;
    "status_codes"?: Array<number>;
    "status_distribution"?: Array<BaselineStatusFrequency>;
    "target_hash": string;
};

export type BodyFile = {
    "content_b64": string;
    "name": string;
};

export type BrowserAvailability = {
    "available": boolean;
    "code": string;
    "version"?: string;
};

export type BrowserCaptureConfig = {
    "allowed_origins": Array<string> | null;
    "id": string;
    "target_url": string;
};

export type BrowserCaptureRecording = {
    "body_truncated": boolean;
    "created_at": string;
    "id": string;
    "method"?: string;
    "origin"?: string;
    "path"?: string;
    "recording_id": string | null;
    "response_status"?: number;
};

export type BrowserCaptureRecordingsPage = {
    "has_more": boolean;
    "items": Array<BrowserCaptureRecording> | null;
    "limit": number;
    "offset": number;
};

export type BrowserCaptureSession = {
    "allowed_origins": Array<string> | null;
    "completed_at"?: string;
    "created_at": string;
    "finalization_pending": boolean;
    "id": string;
    "last_blocked_origin"?: string;
    "last_blocked_reason"?: string;
    "partial": boolean;
    "process_exited": boolean;
    "profile_removed": boolean;
    "reason"?: string;
    "started_at"?: string;
    "stats": BrowserCaptureStats;
    "status": string;
    "target_url": string;
    "updated_at": string;
};

export type BrowserCaptureSessionsPage = {
    "has_more": boolean;
    "items": Array<BrowserCaptureSession> | null;
    "limit": number;
    "offset": number;
};

export type BrowserCaptureStats = {
    "attempted": number;
    "blocked": number;
    "failed": number;
    "in_flight": number;
    "requests": number;
    "saved": number;
    "truncated": number;
};

export type BuildInfo = {
    "dirty"?: boolean;
    "go_version": string;
    "release": string;
    "revision"?: string;
    "source_sha256"?: string;
};

export type Campaign = {
    "active_run_id"?: string;
    "config_revision"?: string;
    "created_at": string;
    "execution": ExecutionStats;
    "finished_at"?: string;
    "id": string;
    "name": string;
    "progress"?: CampaignProgress;
    "recording_ids"?: Array<string>;
    "recording_revision"?: string;
    "started_at"?: string;
    "status": CampaignStatus;
    "updated_at": string;
};

export type CampaignConfig = {
    "anomaly": AnomalyConfig;
    "baseline"?: BaselineConfig;
    "extraction_rules"?: Array<ExtractionRule>;
    "limits": CampaignLimits;
    "llm_backend"?: string;
    "ml"?: MLConfig;
    "mutations": MutationConfig;
    "reproducibility"?: RunInputRetention;
    "target": TargetURL;
    "triage": TriageConfig;
};

export type CampaignConfigView = {
    "anomaly": AnomalyConfig;
    "baseline"?: BaselineConfig;
    "config_revision": string;
    "extraction_rules"?: Array<ExtractionRule>;
    "limits": CampaignLimits;
    "llm_backend"?: string;
    "ml"?: MLConfig;
    "mutations": MutationConfig;
    "reproducibility"?: RunInputRetention;
    "target": TargetURL;
    "triage": TriageConfig;
};

export type CampaignDocument = {
    "active_run_build"?: BuildInfo;
    "as_of": string;
    "author"?: string;
    "campaign": CampaignReportInfo;
    "evidence"?: Array<CampaignEvidence> | null;
    "findings"?: Array<CampaignFinding> | null;
    "generated_at": string;
    "interim": boolean;
    "notice": string;
    "redacted": boolean;
    "reproduction"?: Array<CampaignReproduction> | null;
    "schema_version": number;
    "scope": string;
    "section_titles"?: Record<string, string>;
    "sections": Array<string> | null;
    "summary"?: CampaignSummary;
    "title"?: string;
};

export type CampaignEvidence = {
    "artifact"?: ReportArtifact;
    "artifact_id"?: string;
    "file_verified": boolean;
    "finding_id": string;
    "ml_score"?: MLScore;
    "receipt_state": string;
};

export type CampaignFinding = {
    "created_at": string;
    "endpoint": string;
    "id": string;
    "metadata_truncated": boolean;
    "method": string;
    "minimized": boolean;
    "run_id"?: string;
    "severity": string;
    "status": string;
    "type": string;
};

export type CampaignLimits = {
    "duration_sec": number;
    "endpoint_weights"?: Array<EndpointWeightOverride>;
    "max_tests": number;
    "min_tests_per_endpoint"?: number;
    "req_timeout_ms": number;
    "rps": number;
    "sequence_share"?: number;
    "workers": number;
};

export type CampaignNotifications = {
    "critical_count": number;
    "latest_critical_id"?: string;
};

export type CampaignOptions = {
    "artifact_mode"?: string;
    "author"?: string;
    "format"?: string;
    "preset"?: string;
    "section_titles"?: Record<string, string>;
    "sections"?: Array<string>;
    "title"?: string;
};

export type CampaignProgress = {
    "findings_total": number;
    "tests_done": number;
};

export type CampaignReportInfo = {
    "active_run_id"?: string;
    "created_at": string;
    "finished_at"?: string;
    "id": string;
    "name": string;
    "recorded_findings_counter": number;
    "started_at"?: string;
    "status": CampaignStatus;
    "tests_done": number;
    "updated_at": string;
};

export type CampaignReproduction = {
    "artifact_state"?: string;
    "finding_id": string;
    "instructions"?: Array<string>;
    "reproducibility": number;
    "requested_runs": number;
    "status": string;
    "steps"?: Array<ReportReplayStep>;
};

export type CampaignRun = {
    "algorithm_version": string;
    "build"?: BuildInfo;
    "campaign_id": string;
    "completion_reason"?: string;
    "config_version": number;
    "corpus_sha256"?: string;
    "created_at": string;
    "execution": ExecutionStats;
    "findings_total": number;
    "finished_at"?: string;
    "id": string;
    "inputs_expire_at"?: string;
    "inputs_retained": boolean;
    "observed_findings": number;
    "recording_ids": Array<string> | null;
    "seed": string;
    "source_run_id"?: string;
    "started_at"?: string;
    "status": CampaignStatus;
    "tests_done": number;
};

export type CampaignStats = {
    "campaign_id": string;
    "connection_errors": number;
    "embedding_anomalies": number;
    "execution": ExecutionStats;
    "header_changes": number;
    "isolation_forest_anomalies": number;
    "last_activity_at": string;
    "latency_regressions": number;
    "notifications"?: CampaignNotifications;
    "open_redirects": number;
    "recording_selection": RecordingSelectionStats;
    "reflections": number;
    "regex_matches": number;
    "response_diffs": number;
    "response_size_changes": number;
    "run_id"?: string;
    "server_errors": number;
    "status": CampaignStatus;
    "status_code_changes": number;
    "tests_per_sec": number;
    "tests_total": number;
    "timeouts": number;
};

export const campaignStatusValues = ["CREATED","STARTING","RUNNING","STOPPING","STOPPED","FINISHED","FAILED"] as const;
export type CampaignStatus = typeof campaignStatusValues[number];

export type CampaignSummary = {
    "by_evidence_receipt": Record<string, number> | null;
    "by_reproduction": Record<string, number> | null;
    "by_severity": Record<string, number> | null;
    "by_status": Record<string, number> | null;
    "by_type": Record<string, number> | null;
    "total_findings": number;
};

export type CampaignTimePoint = {
    "at": string;
    "findings_per_sec": number;
    "findings_total": number;
    "interval_seconds": number;
    "requests_sent": number;
    "tests_per_sec": number;
    "tests_total": number;
};

export type CampaignVisualization = {
    "available": boolean;
    "endpoints": Array<EndpointCoverage> | null;
    "endpoints_truncated": boolean;
    "findings_total": number;
    "history_truncated": boolean;
    "latency": Array<LatencyBucket> | null;
    "latency_samples": number;
    "latency_sum_ms": number;
    "points": Array<CampaignTimePoint> | null;
    "request_errors": number;
    "requests_sent": number;
    "run_started_at": string;
    "status_codes": Array<StatusCount> | null;
    "tests_total": number;
    "updated_at": string;
    "version": number;
};

export const captureFailureReasonValues = ["admission_timeout","write_timeout","canceled","storage_limit","invalid_record","closed","write_error"] as const;
export type CaptureFailureReason = typeof captureFailureReasonValues[number];

export type CaptureFailures = {
    "admission_timeout": number;
    "canceled": number;
    "closed": number;
    "invalid_record": number;
    "storage_limit": number;
    "write_error": number;
    "write_timeout": number;
};

export type CaptureStatus = {
    "attempted": number;
    "available": boolean;
    "failed": number;
    "failures": CaptureFailures;
    "in_flight": number;
    "last_failure_at"?: string;
    "last_failure_reason"?: CaptureFailureReason;
    "saved": number;
    "since": string;
};

export type CertCacheUpdate = {
    "cert_dir": string | null;
    "max_entries": number | null;
    "memory_only": boolean | null;
};

export type CertCacheView = {
    "cert_dir": string;
    "max_entries": number;
    "memory_only": boolean;
};

export type ConfigResponse = {
    "api_address": string;
    "artifact_dir": string;
    "cert_cache": CertCacheView;
    "database_uri": string;
    "llm": LLMView;
    "max_body_bytes": number;
    "proxy_address": string;
    "req_timeout": string;
    "revision": string;
    "rps": number;
    "runtime": ProcessLimitsView;
    "shutdown_timeout": string;
    "tls": TLSView;
    "tls_skip_verify": boolean;
    "workers": number;
};

export type ConfigUpdate = {
    "api_address"?: string;
    "artifact_dir"?: string;
    "cert_cache"?: CertCacheUpdate;
    "database_uri"?: string;
    "expected_revision"?: string;
    "llm"?: LLMUpdate;
    "max_body_bytes"?: number;
    "proxy_address"?: string;
    "req_timeout"?: string;
    "rps"?: number;
    "runtime"?: ProcessLimitsUpdate;
    "shutdown_timeout"?: string;
    "tls"?: TLSUpdate;
    "tls_skip_verify"?: boolean;
    "workers"?: number;
};

export type ControlTrend = {
    "baseline_error_rate": number;
    "baseline_ms": number;
    "baseline_stddev_ms": number;
    "error_ewma": number;
    "error_limit": number;
    "errors_active": boolean;
    "latency_active": boolean;
    "latency_ewma_ms": number;
    "latency_limit_ms": number;
    "phase": string;
    "samples": number;
    "scope": string;
};

export type ControlTrends = {
    "alpha": number;
    "dropped_scopes": number;
    "enabled": boolean;
    "epoch": number;
    "ignored": number;
    "method": string;
    "observations": number;
    "recoveries": number;
    "scopes": Array<ControlTrend> | null;
    "signals": number;
    "warmup": number;
};

export type CorpusStats = {
    "available": boolean;
    "cache_hits": number;
    "cache_limit_bytes": number;
    "cached_bytes": number;
    "cached_sessions": number;
    "closed": boolean;
    "exchanges": number;
    "loads": number;
    "peak_cached_bytes": number;
    "sessions": number;
    "snapshot_bytes": number;
    "waits": number;
};

export type CrawlBrowserStep = {
    "action": string;
    "selector"?: string;
    "url"?: string;
    "value"?: string;
};

export type CrawlConfig = {
    "allowed_methods"?: Array<string>;
    "browser_ready_selector"?: string;
    "browser_step_timeout_ms"?: number;
    "browser_steps"?: Array<CrawlBrowserStep>;
    "browser_wait_ms"?: number;
    "cookies"?: Record<string, string>;
    "duration_sec"?: number;
    "headers"?: Record<string, Array<string> | null>;
    "login"?: Array<CrawlLoginStep>;
    "max_body_bytes"?: number;
    "max_depth"?: number;
    "max_requests"?: number;
    "mode"?: string;
    "path_prefix"?: string;
    "request_timeout_ms"?: number;
    "respect_robots"?: boolean;
    "rps"?: number;
    "scope_origins"?: Array<string>;
    "target_url": string;
    "user_agent"?: string;
};

export type CrawlJob = {
    "completed_at"?: string;
    "created_at": string;
    "id": string;
    "messages"?: Array<string>;
    "mode": string;
    "partial": boolean;
    "recording_ids": Array<string> | null;
    "stats": CrawlStats;
    "status": CrawlStatus;
    "target_url": string;
    "updated_at": string;
};

export type CrawlLoginStep = {
    "body_b64"?: string;
    "expect_status"?: number;
    "headers"?: Record<string, Array<string> | null>;
    "method": string;
    "url": string;
};

export type CrawlStats = {
    "discovered": number;
    "errors": number;
    "recorded": number;
    "requests": number;
    "skipped": number;
    "visited": number;
};

export const crawlStatusValues = ["QUEUED","RUNNING","STOPPING","STOPPED","FINISHED","FAILED"] as const;
export type CrawlStatus = typeof crawlStatusValues[number];

export type CreateCampaignRequest = {
    "config": CampaignConfig;
    "name": string;
    "recording_ids": Array<string> | null;
};

export type CurlExport = {
    "command": string;
    "files"?: Array<BodyFile>;
    "limitations"?: Array<string>;
    "request_id": string;
    "shell": string;
};

export type DashboardView = {
    "active_campaigns": number;
    "as_of"?: string;
    "campaigns": number;
    "findings": number;
    "recordings": number;
    "source"?: string;
};

export type DatasetExample = {
    "feature_schema_version": number;
    "features": Record<string, unknown> | null;
    "finding_id": string;
    "group_sha256": string;
    "input_sha256": string;
    "label": string;
    "missing": Array<string> | null;
    "priority"?: number;
    "review_revision": number;
    "schema_version": number;
    "split": string;
};

export type DeletedRecordingsView = {
    "deleted": number;
};

export type EditCampaignInput = {
    "config"?: CampaignConfig;
    "expected_config_revision"?: string;
    "expected_recording_revision"?: string;
    "name"?: string;
    "recording_ids"?: Array<string> | null;
};

export type EmbeddingDetectorConfig = {
    "enabled": boolean;
    "threshold"?: number;
};

export type EmbeddingIdentity = {
    "dimension": number;
    "model": string;
    "model_digest": string;
};

export type EndpointCoverage = {
    "errors": number;
    "findings": number;
    "method": string;
    "mutations_applied": number;
    "path": string;
    "requests_sent": number;
};

export type EndpointWeightOverride = {
    "disabled"?: boolean;
    "method"?: string;
    "path": string;
    "weight"?: number;
};

export type Event = {
    "at": string;
    "entity_id": string;
    "kind": string;
    "revision": number;
    "seq": number;
};

export type EvidenceBody = {
    "captured_bytes": number;
    "diagnostics"?: Array<string>;
    "json_shape"?: string;
    "state": string;
    "truncated": boolean;
};

export type EvidenceRequest = {
    "body": EvidenceBody;
    "exchange_index": number;
    "header_names": Array<string> | null;
    "method": string;
    "path_segments": number;
    "query_parameters": number;
    "source": string;
};

export type EvidenceResponse = {
    "body": EvidenceBody;
    "content_type"?: string;
    "duration_ms": number;
    "exchange_index": number;
    "header_count"?: number;
    "source": string;
    "status": number;
};

export type EvidenceSample = {
    "body": EvidenceBody;
    "content_type"?: string;
    "duration_ms": number;
    "header_count"?: number;
    "observed_bytes"?: number;
    "outcome": string;
    "response_complete"?: boolean;
    "role": string;
    "run": number;
    "source": string;
    "status"?: number;
};

export type Exchange = {
    "duration_ms": number;
    "replay_state"?: ReplayState;
    "request": RequestData;
    "request_id": string;
    "response": ResponseData;
    "started_at": string;
};

export type ExecutionStats = {
    "adaptive_rate": AdaptiveRateStats;
    "artifacts": ArtifactPipelineStats;
    "available": boolean;
    "corpus": CorpusStats;
    "ml"?: MLExecutionStats;
    "mutation_attempts": number;
    "mutation_errors": number;
    "mutations_applied": number;
    "mutations_skipped": number;
    "request_errors": number;
    "requests_attempted": number;
    "requests_rejected": number;
    "requests_sent": number;
    "requests_unsent": number;
    "response_read_errors": number;
    "responses_received": number;
    "state_exploration": StateExplorationStats;
    "tasks_attempted": number;
    "tasks_completed": number;
    "tasks_failed": number;
    "tasks_generated": number;
    "tasks_skipped": number;
    "trends"?: ControlTrends;
    "visualization"?: CampaignVisualization;
};

export type ExportResponse = {
    "sessions": Array<RecordingSession> | null;
};

export type ExtractionRule = {
    "header"?: string;
    "name": string;
    "regex": string;
    "source": string;
};

export type FailureCriterion = {
    "formal_details"?: FindingDetails;
    "http_status"?: number;
    "rule_id"?: string;
    "server_error_evidence"?: ServerErrorEvidence;
    "timeout_evidence"?: TimeoutEvidence;
    "timeout_ms"?: number;
    "timeout_phase"?: string;
    "type": FindingType;
};

export type FieldError = {
    "field": string;
    "message": string;
};

export type Finding = {
    "artifact_id"?: string;
    "campaign_id": string;
    "confirmed_at"?: string;
    "created_at": string;
    "details"?: FindingDetails;
    "endpoint": string;
    "group_id"?: string;
    "human_review"?: FindingReviewSummary;
    "id": string;
    "llm_analysis"?: LLMAnalysis;
    "method": string;
    "minimized": boolean;
    "mutation_ops"?: Array<string>;
    "mutation_payload"?: string;
    "mutation_type"?: string;
    "owasp_category": OWASPCategory;
    "regex_patterns"?: Array<string>;
    "reproduce_attempt_id"?: string;
    "reproduce_enqueued_at"?: string;
    "reproduce_result"?: ReproductionResult;
    "reproduce_runs"?: number;
    "reproduce_status"?: string;
    "reproducibility": number;
    "run_id"?: string;
    "seed_recording_id"?: string;
    "severity": Severity;
    "signature": string;
    "status": FindingStatus;
    "type": FindingType;
};

export type FindingDetails = {
    "baseline_header_value"?: string;
    "baseline_ms"?: number;
    "baseline_size"?: number;
    "baseline_size_stddev"?: number;
    "baseline_status"?: number;
    "body_total_size"?: number;
    "connection_error"?: string;
    "connection_error_kind"?: string;
    "cors_credentials_sent"?: boolean;
    "cors_origin"?: string;
    "exchange_index"?: number;
    "formal_evidence"?: FormalEvidence;
    "grouping"?: GroupingEvidence;
    "header_change"?: string;
    "header_name"?: string;
    "http_status"?: number;
    "json_type_changes"?: Array<string>;
    "latency_threshold_ms"?: number;
    "match_offset"?: number;
    "match_snippet"?: string;
    "minimization"?: MinimizationInfo;
    "ml"?: MLScore;
    "new_json_keys"?: Array<string>;
    "observed_header_value"?: string;
    "observed_ms"?: number;
    "observed_size"?: number;
    "redirect_input"?: string;
    "redirect_location"?: string;
    "reflected_input"?: string;
    "reflection_context"?: string;
    "reflection_encoding"?: string;
    "reflection_offset"?: number;
    "regex_pattern"?: string;
    "rule_id"?: string;
    "server_error_evidence"?: ServerErrorEvidence;
    "size_delta_percent"?: number;
    "size_stddevs"?: number;
    "stack_trace_pattern"?: string;
    "statistics"?: BaselineComparison;
    "timeout_evidence"?: TimeoutEvidence;
    "timeout_ms"?: number;
    "timeout_phase"?: string;
};

export type FindingEvidence = {
    "artifact_id"?: string;
    "campaign_id"?: string;
    "candidate_request"?: EvidenceRequest;
    "candidate_response"?: EvidenceResponse;
    "finding_id": string;
    "finding_type": FindingType;
    "limitations": Array<string> | null;
    "ml_score"?: MLScore;
    "original_candidate_response"?: EvidenceResponse;
    "original_request"?: EvidenceRequest;
    "samples": Array<EvidenceSample> | null;
    "schema_version": number;
    "state": string;
};

export type FindingFeatures = {
    "input_sha256": string;
    "missing": Array<string> | null;
    "schema_version": number;
    "values": Record<string, unknown> | null;
};

export type FindingOccurrence = {
    "campaign_id": string;
    "finding_id": string;
    "first_seen_at": string;
    "run_id": string;
};

export type FindingReview = {
    "created_at": string;
    "features"?: FindingFeatures;
    "finding_id": string;
    "group_sha256"?: string;
    "id": string;
    "input_sha256"?: string;
    "label": string;
    "priority"?: number;
    "reason": string;
    "reviewer": string;
    "revision": number;
};

export type FindingReviewSummary = {
    "label": string;
    "priority"?: number;
    "revision": number;
};

export const findingStatusValues = ["UNCONFIRMED","CONFIRMED"] as const;
export type FindingStatus = typeof findingStatusValues[number];

export type FindingTimelineItem = {
    "created_at": string;
    "endpoint": string;
    "id": string;
    "method": string;
    "mutation_type": string;
    "severity": Severity;
    "status": FindingStatus;
    "type": FindingType;
};

export const findingTypeValues = ["ISOLATION_FOREST_ANOMALY","EMBEDDING_ANOMALY","TIMEOUT","SERVER_ERROR","LATENCY_REGRESSION","REGEX_MATCH","STATUS_CODE_CHANGE","RESPONSE_SIZE_CHANGE","HEADER_CHANGE","RESPONSE_DIFF","CONNECTION_ERROR","OPEN_REDIRECT","REFLECTION"] as const;
export type FindingType = typeof findingTypeValues[number];

export type FindingsExport = {
    "content": string;
    "encoding"?: string;
    "format": string;
    "mime_type": string;
    "next_offset"?: number;
    "partial"?: boolean;
    "redacted": boolean;
};

export type FormalEvidence = {
    "completed_runs": number;
    "control_samples": number;
    "matched_runs": number;
    "rule_id": string;
    "runs": number;
    "samples": Array<FormalSample> | null;
    "verdict": string;
};

export type FormalSample = {
    "body_sha256"?: string;
    "body_size": number;
    "http_status"?: number;
    "matched": boolean;
    "observed_ms": number;
    "outcome": string;
    "response"?: ResponseCapture;
    "role": string;
    "run": number;
};

export type GRPCCampaign = {
    "calls_issued": number;
    "completion_reason"?: RunCompletionReason;
    "created_at": string;
    "error_code"?: string;
    "findings": number;
    "finished_at"?: string;
    "id": string;
    "max_rpcs": number;
    "method": string;
    "run"?: GRPCRunManifest;
    "schema_id": string;
    "started_at"?: string;
    "stats": GRPCReplayStats;
    "status": string;
    "tests": number;
    "updated_at": string;
};

export type GRPCCampaignAction = {
    "config": GRPCCampaignInput;
    "request_key": string;
};

export type GRPCCampaignDocument = {
    "as_of": string;
    "campaign": GRPCCampaign;
    "evidence"?: Array<GRPCReportEvidence> | null;
    "findings"?: Array<GRPCReportFinding> | null;
    "generated_at": string;
    "interim": boolean;
    "notice": string;
    "protocol": string;
    "redacted": boolean;
    "reproduction"?: Array<GRPCReportReproduction> | null;
    "schema_version": number;
    "scope": string;
    "sections": Array<string> | null;
    "summary"?: GRPCReportSummary;
};

export type GRPCCampaignInput = {
    "confirm_runs"?: number;
    "duration_sec"?: number;
    "max_rpcs"?: number;
    "max_tests"?: number;
    "operators"?: Array<string>;
    "recording_id"?: string;
    "request": GRPCReplayInput;
    "rps"?: number;
    "seed"?: number;
};

export type GRPCCampaignPage = {
    "items": Array<GRPCCampaign> | null;
    "limit": number;
    "offset": number;
    "redacted": boolean;
};

export type GRPCCriterion = {
    "kind": string;
    "metadata_key"?: string;
    "status_code"?: number;
    "value_digest"?: string;
};

export type GRPCDetailView = {
    "exchange": GRPCExchangeView;
    "id": string;
    "incomplete": boolean;
    "kind": string;
    "redacted": boolean;
};

export type GRPCDiscoveryAction = {
    "request": GRPCReplayInput;
    "request_key": string;
};

export type GRPCExchangeView = {
    "client_streaming": boolean;
    "duration_ms": number;
    "method": string;
    "request_count": number;
    "request_metadata": Record<string, Array<string> | null> | null;
    "requests": Array<GRPCMessageView> | null;
    "response_count": number;
    "response_headers": Record<string, Array<string> | null> | null;
    "response_trailers": Record<string, Array<string> | null> | null;
    "responses": Array<GRPCMessageView> | null;
    "schema_id": string;
    "server_streaming": boolean;
    "status_code": number;
    "status_details_bytes": number;
    "status_message"?: string;
    "truncated": boolean;
};

export type GRPCFindingPage = {
    "items": Array<GRPCFindingView> | null;
    "limit": number;
    "offset": number;
    "redacted": boolean;
};

export type GRPCFindingView = {
    "campaign_id": string;
    "classification": string;
    "confirmed": boolean;
    "created_at": string;
    "criterion": GRPCCriterion;
    "evidence_truncated": boolean;
    "field": string;
    "id": string;
    "matched": number;
    "method": string;
    "operator": string;
    "redacted": boolean;
    "reproduced": boolean | null;
    "reproduction_calls": number;
    "reproduction_stats": GRPCReplayStats;
    "runs": number;
    "schema_id": string;
};

export type GRPCIDAction = {
    "id": string;
    "request_key": string;
    "tls"?: GRPCReplayTLS;
};

export type GRPCMessageInput = {
    "payload_b64"?: string;
    "request_json"?: string;
};

export type GRPCMessageView = {
    "bytes": number;
    "index": number;
    "json"?: unknown;
    "truncated": boolean;
    "unavailable"?: string;
};

export type GRPCMethod = {
    "client_streaming": boolean;
    "input_type": string;
    "output_type": string;
    "path": string;
    "server_streaming": boolean;
};

export type GRPCRecordingAction = {
    "id": string;
    "request_key": string;
    "schema_id"?: string;
    "tls"?: GRPCReplayTLS;
};

export type GRPCRecordingPage = {
    "items": Array<GRPCRecordingView> | null;
    "limit": number;
    "offset": number;
    "redacted": boolean;
};

export type GRPCRecordingView = {
    "client_streaming": boolean;
    "created_at": string;
    "duration_ms": number;
    "id": string;
    "incomplete": boolean;
    "method": string;
    "redacted": boolean;
    "request_bytes": number;
    "request_messages": number;
    "response_bytes": number;
    "response_messages": number;
    "schema_id": string;
    "server_streaming": boolean;
    "status_code": number;
    "streaming_shape_known": boolean;
};

export type GRPCReplayAction = {
    "record"?: boolean;
    "request": GRPCReplayInput;
    "request_key": string;
};

export type GRPCReplayInput = {
    "max_messages"?: number;
    "max_response_bytes"?: number;
    "max_total_bytes"?: number;
    "messages"?: Array<GRPCMessageInput>;
    "metadata"?: Record<string, Array<string> | null>;
    "method": string;
    "payload_b64"?: string;
    "request_json"?: string;
    "schema_id": string;
    "stream"?: boolean;
    "target_url": string;
    "timeout_ms"?: number;
    "tls"?: GRPCReplayTLS;
};

export type GRPCReplayStats = {
    "attempts": number;
    "headers_received": number;
    "headers_sent": number;
    "messages_received": number;
    "messages_sent": number;
    "retries_rejected": number;
};

export type GRPCReplayTLS = {
    "client_cert_pem"?: string;
    "client_key_pem"?: string;
    "root_ca_pem"?: string;
};

export type GRPCReportCriterion = {
    "kind": string;
    "status_code": number;
};

export type GRPCReportEvidence = {
    "contents_exported": boolean;
    "finding_id": string;
    "integrity_verified": boolean;
    "stored_in_private_database": boolean;
    "truncated": boolean;
};

export type GRPCReportFinding = {
    "classification": string;
    "confirmation_matched": number;
    "confirmation_runs": number;
    "confirmed": boolean;
    "created_at": string;
    "criterion": GRPCReportCriterion;
    "field"?: string;
    "id": string;
    "metadata_truncated": boolean;
    "method": string;
    "operator": string;
    "schema_id": string;
};

export type GRPCReportReproduction = {
    "calls_issued": number;
    "finding_id": string;
    "stats": GRPCReplayStats;
    "status": string;
};

export type GRPCReportSummary = {
    "by_confirmation": Record<string, number> | null;
    "by_criterion": Record<string, number> | null;
    "by_reproduction": Record<string, number> | null;
    "total_findings": number;
};

export type GRPCRunManifest = {
    "algorithm_version": string;
    "build"?: BuildInfo;
    "config_version": number;
    "confirm_runs": number;
    "duration_sec": number;
    "id": string;
    "max_rpcs": number;
    "max_tests": number;
    "operators": Array<string> | null;
    "recording_id"?: string;
    "request_bytes": number;
    "request_messages": number;
    "rps": number;
    "schema_digest": string;
    "seed": string;
    "stream": boolean;
};

export type GRPCSchemaView = {
    "created_at": string;
    "digest": string;
    "entrypoints": Array<string> | null;
    "file_count": number;
    "id": string;
    "method_count": number;
    "methods": Array<GRPCMethod> | null;
    "next_offset"?: number;
};

export type GRPCStopAction = {
    "id": string;
    "request_key"?: string;
    "tls"?: GRPCReplayTLS;
};

export type GroupingEvidence = {
    "fingerprint": string;
    "kind": string;
    "version": number;
};

export type ImportRequest = {
    "sessions": Array<RecordingSession> | null;
};

export type ImportResult = {
    "errors"?: Array<string>;
    "failed": number;
    "filtered"?: number;
    "imported": number;
    "session_ids": Array<string> | null;
    "skipped": number;
    "skipped_session_ids": Array<string> | null;
    "source_entries"?: number;
    "source_version"?: string;
    "total": number;
};

export type Input = {
    "files": Array<Source> | null;
};

export type IsolationConfig = {
    "enabled": boolean;
    "seed"?: number;
    "threshold"?: number;
    "training_samples"?: number;
};

export type LLMAnalysis = {
    "analyzed_at": string;
    "classification": string;
    "confidence": number;
    "description": string;
    "exploitability": string;
    "model_used": string;
    "remediation": string;
    "root_cause"?: LLMRootCause;
    "severity": Severity;
};

export type LLMBackendInfo = {
    "enabled": boolean;
    "id": string;
    "model": string;
    "provider": string;
};

export type LLMMutationConfig = {
    "enabled": boolean;
    "max_payloads"?: number;
    "max_targets"?: number;
    "timeout_sec"?: number;
};

export type LLMMutationProvenance = {
    "model": string;
    "plan_sha256": string;
    "prompt_version": string;
    "target_id": string;
    "version": number;
};

export type LLMReport = {
    "advisory": boolean;
    "campaign_id": string;
    "content"?: string;
    "created_at": string;
    "deadline_at": string;
    "error_code"?: string;
    "finished_at"?: string;
    "input_sha256": string;
    "model_requested": string;
    "model_used"?: string;
    "outcome_unknown": boolean;
    "prompt_version": string;
    "report_id": string;
    "selected": number;
    "source_as_of": string;
    "status": string;
    "updated_at": string;
};

export type LLMReportInput = {
    "finding_ids"?: Array<string>;
};

export type LLMRootCause = {
    "advisory": boolean;
    "category": string;
    "confidence": number;
    "evidence": Array<RootCauseReference> | null;
    "limitations": Array<string> | null;
    "schema_version": number;
    "state": string;
    "summary": string;
};

export type LLMUpdate = {
    "api_key": string | null;
    "base_url": string | null;
    "context_preflight": string | null;
    "context_tokens": number | null;
    "enabled": boolean | null;
    "managed_model": string | null;
    "max_tokens": number | null;
    "mode": string | null;
    "model": string | null;
    "provider": string | null;
    "response_format": string | null;
    "timeout": string | null;
};

export type LLMView = {
    "api_key": string;
    "base_url": string;
    "context_preflight": string;
    "context_tokens": number;
    "enabled": boolean;
    "managed_model": string;
    "max_tokens": number;
    "mode": string;
    "model": string;
    "provider": string;
    "response_format": string;
    "timeout": string;
};

export type LatencyBucket = {
    "count": number;
    "label": string;
    "upper_bound_ms"?: number;
};

export type Limits = {
    "child_launches": number;
    "concurrency": number;
    "duration_seconds": number;
    "model_calls": number;
    "rate": number;
    "replans": number;
    "target_attempts": number;
    "tokens": number;
};

export type LlmBackendsView = {
    "backends": Array<LLMBackendInfo> | null;
};

export type LocalModelArtifact = {
    "bytes": number;
    "sha256": string;
};

export type LocalModelCatalogEntry = {
    "bytes": number;
    "filename": string;
    "id": string;
    "name": string;
    "sha256": string;
};

export type LocalModelSetup = {
    "download": boolean;
    "existing_path"?: string;
    "model_id": string;
};

export type LocalModelStatus = {
    "active_requests": number;
    "completed_bytes": number;
    "error_code": string;
    "model_available": boolean;
    "models": Array<LocalModelCatalogEntry> | null;
    "runtime_version": string;
    "state": string;
    "supported": boolean;
    "total_bytes": number;
};

export type MLCapabilities = {
    "advisory": boolean;
    "embeddings": MLEmbeddingCapability;
    "isolation_forest": MLIsolationCapability;
    "limits": MLCapabilityLimits;
    "paused"?: boolean;
    "reason_code"?: string;
    "schema_version": number;
};

export type MLCapabilityLimits = {
    "fit_timeout_seconds": number;
    "max_batch": number;
    "max_body_bytes": number;
    "max_cache_entries": number;
    "provider_timeout_seconds": number;
};

export type MLClassificationMetrics = {
    "accuracy": number;
    "auroc": number;
    "average_precision": number;
    "balanced_accuracy": number;
    "brier": number;
    "examples": number;
    "f1": number;
    "false_negative": number;
    "false_positive": number;
    "groups": number;
    "precision"?: number;
    "recall": number;
    "true_negative": number;
    "true_positive": number;
};

export type MLConfig = {
    "embeddings": EmbeddingDetectorConfig;
    "isolation_forest": IsolationConfig;
    "max_control_requests"?: number;
};

export type MLCriterion = {
    "config": MLConfig;
    "control": RecordingSession;
    "control_index": number;
    "max_age_seconds": number;
    "rules"?: Array<ExtractionRule>;
    "score": MLScore;
    "stop_redirect": boolean;
};

export type MLDBSCANResult = {
    "algorithm_version": string;
    "assignments": Array<number> | null;
    "clusters": number;
    "core": Array<boolean> | null;
    "dimension": number;
    "epsilon": number;
    "min_samples": number;
    "noise": number;
    "reason_code"?: string;
    "schema_version": number;
    "sizes": Array<number> | null;
    "state": string;
};

export type MLDetectorStats = {
    "anomalies": number;
    "evaluated": number;
    "last_reason_code"?: string;
    "last_state": string;
    "states": Record<string, number> | null;
};

export type MLEmbeddingCapability = {
    "available": boolean;
    "dimension"?: number;
    "enabled": boolean;
    "model"?: string;
    "model_digest"?: string;
    "provider": string;
    "reason_code"?: string;
    "state": string;
};

export type MLExecutionStats = {
    "cache_hits": number;
    "control_requests": number;
    "embeddings": MLDetectorStats;
    "enabled": boolean;
    "fits": number;
    "isolation_forest": MLDetectorStats;
};

export type MLIsolationCapability = {
    "algorithm_version": string;
    "available": boolean;
    "feature_schema_version": number;
    "max_samples": number;
    "min_samples": number;
    "subsample": number;
    "trees": number;
};

export type MLRankingMetrics = {
    "baseline_ndcg_at_10": number;
    "baseline_pairwise_accuracy": number;
    "comparable_pairs": number;
    "examples": number;
    "groups": number;
    "ndcg_at_10": number;
    "pairwise_accuracy": number;
};

export type MLScore = {
    "algorithm_version": string;
    "detector": string;
    "dimension"?: number;
    "expires_at": string;
    "feature_schema_version": number;
    "input_sha256": string;
    "limitations": Array<string> | null;
    "measured_at": string;
    "model"?: string;
    "model_digest"?: string;
    "reason_code"?: string;
    "samples": number;
    "scope_sha256": string;
    "score"?: number;
    "seed": number;
    "state": string;
    "threshold": number;
};

export type MLTriageClassifierPrediction = {
    "false_positive_score"?: number;
    "predicted_label"?: string;
    "reason_code"?: string;
    "state": string;
};

export type MLTriageClassifierSummary = {
    "algorithm_version": string;
    "reason_code"?: string;
    "state": string;
    "test"?: MLClassificationMetrics;
    "test_baseline"?: MLClassificationMetrics;
    "train_samples": number;
    "validation"?: MLClassificationMetrics;
    "validation_baseline"?: MLClassificationMetrics;
};

export type MLTriageClusterConfig = {
    "epsilon": number;
    "min_samples": number;
};

export type MLTriageDatasetCounts = {
    "duplicates_removed": number;
    "input_examples": number;
    "test": MLTriageSplitCounts;
    "train": MLTriageSplitCounts;
    "validation": MLTriageSplitCounts;
};

export type MLTriageFeatureCoverage = {
    "test": MLTriageSplitFeatureCoverage;
    "train": MLTriageSplitFeatureCoverage;
    "validation": MLTriageSplitFeatureCoverage;
};

export type MLTriageModelRecord = {
    "campaign_id": string;
    "created_at": string;
    "model_digest": string;
    "model_id": string;
    "summary": MLTriageSummary;
    "training_campaign_ids": Array<string> | null;
};

export type MLTriagePrediction = {
    "advisory": boolean;
    "classifier": MLTriageClassifierPrediction;
    "feature_schema_version": number;
    "input_sha256": string;
    "limitations": Array<string> | null;
    "model_digest": string;
    "ranker": MLTriageRankerPrediction;
    "schema_version": number;
};

export type MLTriageRankerPrediction = {
    "priority_score"?: number;
    "reason_code"?: string;
    "state": string;
};

export type MLTriageRankerSummary = {
    "algorithm_version": string;
    "reason_code"?: string;
    "state": string;
    "test"?: MLRankingMetrics;
    "train_pairs": number;
    "train_samples": number;
    "validation"?: MLRankingMetrics;
};

export type MLTriageRun = {
    "advisory": boolean;
    "campaign_id": string;
    "cluster_config"?: MLTriageClusterConfig;
    "clustering"?: MLDBSCANResult;
    "clustering_finding_ids"?: Array<string>;
    "clustering_identity"?: EmbeddingIdentity;
    "clustering_input_sha256"?: string;
    "clustering_reason"?: string;
    "clustering_state": string;
    "created_at": string;
    "excluded": number;
    "input_sha256": string;
    "limitations": Array<string> | null;
    "model_digest": string;
    "model_id": string;
    "run_id": string;
    "scored": number;
    "selected": number;
    "status": string;
};

export type MLTriageRunInput = {
    "cluster"?: MLTriageClusterConfig;
    "finding_ids"?: Array<string>;
    "model_id": string;
};

export type MLTriageRunItem = {
    "cluster_core"?: boolean;
    "cluster_id"?: number;
    "cluster_reason"?: string;
    "cluster_state": string;
    "finding_id": string;
    "input_sha256"?: string;
    "prediction"?: MLTriagePrediction;
    "rank"?: number;
    "reason_code"?: string;
    "state": string;
    "training_member": boolean;
};

export type MLTriageSplitCounts = {
    "examples": number;
    "false_positive": number;
    "false_positive_groups": number;
    "groups": number;
    "priority_examples": number;
    "priority_groups": number;
    "priority_levels": number;
    "true_positive": number;
    "true_positive_groups": number;
};

export type MLTriageSplitFeatureCoverage = {
    "current_examples": number;
    "legacy_examples": number;
    "present": Record<string, number> | null;
};

export type MLTriageSummary = {
    "advisory": boolean;
    "algorithm_version": string;
    "classifier": MLTriageClassifierSummary;
    "config": MLTriageTrainConfig;
    "dataset_sha256": string;
    "feature_coverage"?: MLTriageFeatureCoverage;
    "feature_schema_version": number;
    "label_source": string;
    "limitations": Array<string> | null;
    "model_digest": string;
    "ranker": MLTriageRankerSummary;
    "samples": MLTriageDatasetCounts;
    "schema_version": number;
    "state": string;
};

export type MLTriageTrainConfig = {
    "max_depth": number;
    "rank_iterations": number;
    "seed": number;
    "trees": number;
};

export type MLTriageTrainingInput = {
    "config"?: MLTriageTrainConfig;
    "training_campaign_ids"?: Array<string>;
};

export type Message = {
    "applied": boolean;
    "id": string;
    "kind": string;
    "origin_delegation_id"?: string;
    "question_id"?: string;
    "text": string;
};

export type MessageView = {
    "message": string;
};

export type MinimizationInfo = {
    "changed": boolean;
    "checks": number;
    "formal_evidence"?: FormalEvidence;
    "kept_original_indices": Array<number> | null;
    "limit_reached": boolean;
    "max_checks": number;
    "original_sha256": string;
    "reduced_sha256"?: string;
    "server_error_evidence"?: ServerErrorEvidence;
    "timeout_evidence"?: TimeoutEvidence;
    "verdict": string;
};

export type MinimizationRecord = {
    "info": MinimizationInfo | null;
    "original_control_session"?: RecordingSession;
    "original_matched_exchange_index": number;
    "original_sequence_criterion"?: SequenceCriterion;
    "original_session"?: RecordingSession;
    "originals_omitted"?: boolean;
};

export type MutationCatalogView = {
    "categories": Array<OperatorCategory> | null;
};

export type MutationChange = {
    "category": string;
    "expected_rules"?: Array<FindingType>;
    "family": string;
    "json_pointer"?: string;
    "llm"?: LLMMutationProvenance;
    "locator": string;
    "mode": string;
    "new_value": string;
    "old_value": string;
    "operator": string;
    "target"?: string;
};

export type MutationConfig = {
    "allow_malformed_encoding"?: boolean;
    "allow_malformed_headers"?: boolean;
    "allow_malformed_json"?: boolean;
    "allow_malformed_multipart"?: boolean;
    "allow_malformed_uri"?: boolean;
    "auth": boolean;
    "auth_confusion_key"?: string;
    "auth_hmac_key"?: string;
    "auth_operators"?: Array<string>;
    "combine_mutations"?: boolean;
    "cors": boolean;
    "cors_operators"?: Array<string>;
    "dependency_inference": boolean;
    "encoding": boolean;
    "encoding_operators"?: Array<string>;
    "grammar": boolean;
    "grammar_bnf"?: string;
    "grammar_operators"?: Array<string>;
    "grammar_start"?: string;
    "graphql": boolean;
    "graphql_max_aliases"?: number;
    "graphql_max_batch"?: number;
    "graphql_max_depth"?: number;
    "graphql_operators"?: Array<string>;
    "header_dictionary"?: Record<string, Array<string> | null>;
    "header_endpoint_dictionary"?: Record<string, Record<string, Array<string> | null> | null>;
    "header_operators"?: Array<string>;
    "headers": boolean;
    "intensity": number;
    "json_body": boolean;
    "json_operators"?: Array<string>;
    "llm"?: LLMMutationConfig;
    "max_body_len"?: number;
    "max_header_len"?: number;
    "max_sequence_len"?: number;
    "max_url_len"?: number;
    "multipart_body": boolean;
    "multipart_operators"?: Array<string>;
    "param_operators"?: Array<string>;
    "params": boolean;
    "path_query": boolean;
    "primitive_body"?: boolean;
    "primitive_operators"?: Array<string>;
    "schema_aware"?: boolean;
    "sequence": boolean;
    "sequence_operators"?: Array<string>;
    "state_machine": boolean;
    "state_machine_limits"?: StateMachineLimits;
    "uri_operators"?: Array<string>;
    "xml_body": boolean;
    "xml_operators"?: Array<string>;
    "xml_xxe_uri"?: string;
};

export type MutationTrace = {
    "changes_by_exchange": Array<Array<MutationChange> | null> | null;
    "request_ids": Array<string> | null;
    "sequence_changes"?: Array<MutationChange>;
    "stage": string;
    "version": number;
};

export const oWASPCategoryValues = ["A01_BROKEN_ACCESS_CONTROL","A02_SECURITY_MISCONFIGURATION","A03_SOFTWARE_SUPPLY_CHAIN","A04_CRYPTOGRAPHIC_FAILURES","A05_INJECTION","A06_INSECURE_DESIGN","A07_AUTHENTICATION_FAILURES","A08_SOFTWARE_DATA_INTEGRITY","A09_SECURITY_LOGGING_ALERTING","A10_EXCEPTIONAL_CONDITIONS","UNCATEGORIZED"] as const;
export type OWASPCategory = typeof oWASPCategoryValues[number];

export type Operation = {
    "created_at": string;
    "error_code"?: string;
    "id": string;
    "kind": string;
    "resource_id"?: string;
    "result"?: unknown;
    "run_id"?: string;
    "status": string;
    "updated_at": string;
};

export type OperatorCategory = {
    "default_operators": Array<string> | null;
    "enabled_field": string;
    "exploration_operators"?: Array<string>;
    "id": string;
    "inference_operators"?: Array<string>;
    "label": string;
    "operators": Array<OperatorDefinition> | null;
    "operators_field"?: string;
};

export type OperatorDefinition = {
    "name": string;
    "requires"?: Array<string>;
};

export type ParameterHint = {
    "content_type"?: string;
    "enum"?: Array<string>;
    "format"?: string;
    "json_pointer"?: string;
    "location": string;
    "max_length"?: number;
    "maximum"?: number;
    "min_length"?: number;
    "minimum"?: number;
    "name": string;
    "original_value"?: string;
    "path_style"?: string;
    "path_template"?: string;
    "required"?: boolean;
    "serialized_value"?: string;
    "type"?: string;
};

export const planningModeValues = ["","saved_analysis"] as const;
export type PlanningMode = typeof planningModeValues[number];

export type ProcessLimitsUpdate = {
    "max_workers"?: number;
    "rps"?: number;
};

export type ProcessLimitsView = {
    "max_workers": number;
    "rps": number;
};

export type ProtoImportResult = {
    "created": boolean;
    "schema": GRPCSchemaView;
};

export type QuickCreateCampaignRequest = {
    "filter": AddRecordingsRequest;
    "name": string;
};

export type RecordingEntryPage = {
    "items": Array<Exchange> | null;
    "max_body_bytes": number;
    "next_offset"?: number;
    "offset": number;
    "recording_id": string;
};

export const recordingKindValues = ["independent","scenario","unclassified"] as const;
export type RecordingKind = typeof recordingKindValues[number];

export type RecordingKindInput = {
    "kind": RecordingKind;
};

export type RecordingOrigin = {
    "host": string;
    "origin": string;
    "paths": Array<RecordingPath> | null;
    "port": number;
    "recording_count": number;
    "scheme": string;
};

export type RecordingPath = {
    "children": Array<RecordingPath> | null;
    "full_path": string;
    "recording_count": number;
    "segment": string;
};

export type RecordingSelectionStats = {
    "available": boolean;
    "exchanges": number;
    "found": number;
    "selected": number;
};

export type RecordingSession = {
    "created_at": string;
    "entries"?: Array<Exchange>;
    "entry_count"?: number;
    "id": string;
    "kind"?: RecordingKind;
    "schema_version": number;
    "source"?: string;
    "target": TargetInfo;
};

export type RecordingTreePage = {
    "counts_scope": string;
    "items": Array<RecordingOrigin> | null;
    "next_offset"?: number;
    "partial"?: boolean;
};

export type ReplayState = {
    "bindings"?: Array<ValueBinding>;
    "expected_sources"?: Array<ValueRef>;
    "step": string;
    "stop_on_failure"?: boolean;
    "stop_redirect"?: boolean;
    "suppress_cookies"?: boolean;
};

export type ReportArtifact = {
    "content"?: unknown;
    "redacted": boolean;
    "state": string;
    "steps"?: Array<ReportReplayStep>;
    "verified": boolean;
};

export type ReportAttempt = {
    "delegation_ref": string;
    "evidence_ref": string;
    "finding_ref": string;
    "ref": string;
    "result": AttemptResult;
    "run_ref": string;
    "source_snapshot": ReportIdentity;
    "state": AttemptState;
    "step_ref": string;
};

export type ReportFinding = {
    "evidence": unknown;
    "evidence_ref": string;
    "evidence_state": string;
    "finding_ref": string;
    "run_refs": Array<string> | null;
    "severity": string;
    "status": string;
    "type": string;
};

export type ReportIdentity = {
    "available": boolean;
    "kind": string;
    "policy"?: unknown;
    "ref": string;
    "sha256": string;
};

export type ReportReplayStep = {
    "endpoint": string;
    "matched": boolean;
    "method": string;
    "order": number;
};

export type ReportStep = {
    "continued_by_step_id"?: string;
    "ref": string;
    "required": boolean;
    "result"?: RoleResult;
    "role": string;
    "status": string;
    "superseded": boolean;
};

export type ReproduceRequest = {
    "runs": number;
};

export type ReproductionAcceptedView = {
    "enqueued_at": string;
    "finding_id": string;
    "reproduce_status": string;
    "runs": number;
};

export type ReproductionArtifact = {
    "campaign_id": string;
    "failure_criterion": FailureCriterion;
    "finding_id": string;
    "formal_anomaly_config"?: AnomalyConfig;
    "formal_control_session"?: RecordingSession;
    "formal_extraction_rules"?: Array<ExtractionRule>;
    "matched_exchange_index"?: number;
    "minimization"?: MinimizationRecord;
    "ml"?: MLCriterion;
    "ml_score"?: MLScore;
    "mutation_ops"?: Array<string>;
    "mutation_seed": string;
    "mutation_trace"?: MutationTrace;
    "operators_by_exchange"?: Array<Array<string> | null>;
    "run_id"?: string;
    "schema_version": number;
    "sequence_criterion"?: SequenceCriterion;
    "server_error_control_session"?: RecordingSession;
    "server_error_extraction_rules"?: Array<ExtractionRule>;
    "session": RecordingSession;
    "target": TargetURL;
    "timeout_control_session"?: RecordingSession;
    "timeout_extraction_rules"?: Array<ExtractionRule>;
};

export type ReproductionResult = {
    "completed_runs": number;
    "error_code"?: string;
    "healthy_controls": number;
    "matched_runs": number;
    "runs": number;
    "samples"?: Array<ReproductionSample>;
    "verdict": string;
};

export type ReproductionSample = {
    "body_sha256"?: string;
    "http_status"?: number;
    "matched"?: boolean;
    "observed_ms": number;
    "outcome": string;
    "role": string;
    "run": number;
};

export type RequestData = {
    "body_b64"?: string;
    "body_truncated": boolean;
    "force_query"?: boolean;
    "headers"?: Record<string, Array<string> | null>;
    "http1_framing"?: string;
    "method": string;
    "path": string;
    "query"?: string;
    "schema_hints"?: Array<ParameterHint>;
};

export type Resource = {
    "action_id": string;
    "id": string;
    "kind": string;
    "resource_id": string;
    "run_id"?: string;
    "status": string;
};

export type ResponseCapture = {
    "body_b64"?: string;
    "body_omitted"?: boolean;
    "captured_bytes": number;
    "complete": boolean;
    "content_type"?: string;
    "header_count": number;
    "observed_bytes": number;
    "truncated": boolean;
};

export type ResponseCluster = {
    "cluster_id": number;
    "share": number;
    "size": number;
};

export type ResponseClusterItem = {
    "artifact_id"?: string;
    "artifact_sha256"?: string;
    "captured_bytes": number;
    "cluster_id"?: number;
    "distance"?: number;
    "exchange_index"?: number;
    "finding_id": string;
    "reason_code"?: string;
    "source"?: string;
    "state": string;
};

export type ResponseClusterLimits = {
    "max_artifact_bytes": number;
    "max_body_bytes": number;
    "max_findings": number;
    "max_iterations": number;
    "max_read_bytes": number;
    "max_terms": number;
    "max_tokens_per_body": number;
    "timeout_seconds": number;
};

export type ResponseClusterRequest = {
    "clusters"?: number;
    "finding_ids"?: Array<string>;
    "seed"?: number;
};

export type ResponseClusterRun = {
    "algorithm_version": string;
    "campaign_id": string;
    "clustered": number;
    "clusters": Array<ResponseCluster> | null;
    "created_at": string;
    "effective_clusters": number;
    "excluded": number;
    "input_sha256": string;
    "iterations": number;
    "limitations": Array<string> | null;
    "limits": ResponseClusterLimits;
    "requested_clusters": number;
    "run_id": string;
    "schema_version": number;
    "seed": number;
    "selected": number;
    "source_kind": string;
    "status": string;
    "tokenizer_version": string;
    "vocabulary_limited": boolean;
    "vocabulary_size": number;
};

export type ResponseData = {
    "body_b64"?: string;
    "body_truncated": boolean;
    "headers"?: Record<string, Array<string> | null>;
    "status": number;
};

export type ReviewInput = {
    "expected_revision": number | null;
    "label": string;
    "priority"?: number;
    "reason": string;
    "reviewer": string;
};

export type RoleFailure = {
    "code": string;
    "message": string;
    "retryable": boolean;
};

export type RoleResult = {
    "data": unknown;
    "limitations": Array<string> | null;
    "outcome": string;
    "questions": Array<string> | null;
    "schema_version": number;
    "summary": string;
};

export type RootCauseReference = {
    "marker": string;
    "source": string;
};

export const runCompletionReasonValues = ["COMPLETED","TEST_LIMIT","REQUEST_LIMIT","DURATION_LIMIT","USER_STOPPED","RUNTIME_SHUTDOWN","PROCESS_INTERRUPTED","CANCELED","EXECUTION_FAILED","STARTUP_FAILED","STORAGE_LIMIT"] as const;
export type RunCompletionReason = typeof runCompletionReasonValues[number];

export type RunInputRetention = {
    "retain_inputs": boolean;
    "retention_hours"?: number;
};

export type RuntimeField = {
    "effective": string;
    "fallback"?: boolean;
    "redacted"?: boolean;
    "source": SettingSource;
};

export type RuntimeSettings = {
    "fields": Record<string, RuntimeField> | null;
    "restart_required": boolean;
};

export type SequenceCriterion = {
    "consumer": number;
    "control_index": number;
    "operator": string;
    "order": Array<number> | null;
    "producer": number;
    "state_transition"?: StateTransitionCriterion;
};

export type ServerErrorEvidence = {
    "completed_runs": number;
    "control_statuses"?: Array<number>;
    "healthy_control_pairs": number;
    "http_status": number;
    "matched_runs": number;
    "runs": number;
    "samples"?: Array<ServerErrorSample>;
    "verdict": string;
};

export type ServerErrorSample = {
    "body_sha256"?: string;
    "body_size": number;
    "http_status"?: number;
    "observed_ms": number;
    "outcome": string;
    "response"?: ResponseCapture;
    "response_snippet_b64"?: string;
    "role": string;
    "run": number;
    "timeout_ms": number;
};

export const settingSourceValues = ["default","file","environment","flag","runtime"] as const;
export type SettingSource = typeof settingSourceValues[number];

export const severityValues = ["CRITICAL","HIGH","MEDIUM","LOW","INFO"] as const;
export type Severity = typeof severityValues[number];

export type Source = {
    "content": string;
    "name": string;
};

export const stateValues = ["planning","ready","running","waiting_user","stopping","completed","partial","failed","cancelled","interrupted"] as const;
export type State = typeof stateValues[number];

export type StateExplorationStats = {
    "abandoned": number;
    "enabled": boolean;
    "exhausted": boolean;
    "in_flight": number;
    "incomplete": number;
    "limit_reached": boolean;
    "models": number;
    "observed": number;
    "recorded_transitions": number;
    "scheduled": number;
    "states": number;
    "successful": number;
    "transitions": number;
    "unsupported_models": number;
};

export type StateMachineLimits = {
    "max_depth"?: number;
    "max_models"?: number;
    "max_states"?: number;
    "max_transitions"?: number;
};

export type StateTransitionCriterion = {
    "action": number;
    "from": string;
    "version": number;
};

export type StatusCount = {
    "count": number;
    "status": number;
};

export type TLSUpdate = {
    "disable_session_tickets": boolean | null;
    "handshake_timeout": string | null;
    "min_version": string | null;
};

export type TLSView = {
    "disable_session_tickets": boolean;
    "handshake_timeout": string;
    "min_version": string;
};

export type TargetInfo = {
    "host": string;
    "path": string;
    "port": number;
    "scheme": string;
};

export type TargetURL = {
    "base_url": string;
};

export type TaskReport = {
    "accounting": Usage;
    "accounting_revision": number;
    "completion_eligible": boolean;
    "created_at": string;
    "facts_sha256": string;
    "fallback": boolean;
    "kind": string;
    "limitations": Array<string> | null;
    "manifest_complete": boolean;
    "pending_steps": Array<ReportStep> | null;
    "priority_finding_ids": Array<string> | null;
    "question_count": number;
    "question_refs": Array<string> | null;
    "questions": Array<string> | null;
    "recommendations": unknown;
    "reporter_delegation_ref"?: string;
    "reporter_required": boolean;
    "reporting_status": string;
    "schema_version": number;
    "source_ref": string;
    "source_sha256": string;
    "summary": string;
    "task_id": string;
};

export type TimelineView = {
    "campaign_id": string;
    "items": Array<FindingTimelineItem> | null;
    "limit": number;
    "offset": number;
};

export type TimeoutEvidence = {
    "completed_runs": number;
    "healthy_control_pairs": number;
    "matched_runs": number;
    "runs": number;
    "samples"?: Array<TimeoutSample>;
    "verdict": string;
};

export type TimeoutSample = {
    "http_status"?: number;
    "observed_ms": number;
    "outcome": string;
    "phase"?: string;
    "response"?: ResponseCapture;
    "role": string;
    "run": number;
    "timeout_ms": number;
};

export type TrafficActivity = {
    "id": string;
    "kind": string;
    "phase": string;
};

export type TriageConfig = {
    "confirm_runs": number;
    "enable_minimization": boolean;
};

export type Usage = {
    "child_launches": number;
    "input_tokens": number;
    "model_calls": number;
    "output_tokens": number;
    "replans": number;
    "target_attempts": number;
};

export type ValueBinding = {
    "allow_missing"?: boolean;
    "producer_step": string;
    "recorded_value": string;
    "source": ValueRef;
    "target": ValueRef;
    "target_type"?: string;
};

export type ValueRef = {
    "index"?: number;
    "key"?: string;
    "location": string;
    "prefix"?: string;
};

export type VisualizationView = {
    "campaign_id": string;
    "status": CampaignStatus;
    "visualization": CampaignVisualization | null;
};

export const workspaceExecutionPhaseValues = ["orchestration","planner","owned_work","report"] as const;
export type WorkspaceExecutionPhase = typeof workspaceExecutionPhaseValues[number];

export const workspaceExecutionStateValues = ["running","paused"] as const;
export type WorkspaceExecutionState = typeof workspaceExecutionStateValues[number];

// Generated structural validation stays aligned with the public wire schemas.
function isControlWireObject(value: unknown): value is Record<string, unknown> {
    return value !== null && typeof value === "object" && !Array.isArray(value);
}
export function isCaptureStatus(value: unknown): value is CaptureStatus {
    return (isControlWireObject(value) && Number.isSafeInteger(value["attempted"]) && typeof value["available"] === "boolean" && Number.isSafeInteger(value["failed"]) && (isControlWireObject(value["failures"]) && Number.isSafeInteger(value["failures"]["admission_timeout"]) && Number.isSafeInteger(value["failures"]["canceled"]) && Number.isSafeInteger(value["failures"]["closed"]) && Number.isSafeInteger(value["failures"]["invalid_record"]) && Number.isSafeInteger(value["failures"]["storage_limit"]) && Number.isSafeInteger(value["failures"]["write_error"]) && Number.isSafeInteger(value["failures"]["write_timeout"])) && Number.isSafeInteger(value["in_flight"]) && (value["last_failure_at"] === undefined || (typeof value["last_failure_at"] === "string" && Number.isFinite(Date.parse(value["last_failure_at"])))) && (value["last_failure_reason"] === undefined || (value["last_failure_reason"] === "admission_timeout" || value["last_failure_reason"] === "write_timeout" || value["last_failure_reason"] === "canceled" || value["last_failure_reason"] === "storage_limit" || value["last_failure_reason"] === "invalid_record" || value["last_failure_reason"] === "closed" || value["last_failure_reason"] === "write_error")) && Number.isSafeInteger(value["saved"]) && (typeof value["since"] === "string" && Number.isFinite(Date.parse(value["since"]))));
}

export function isCampaignRun(value: unknown): value is CampaignRun {
    return (isControlWireObject(value) && (typeof value["algorithm_version"] === "string") && (value["build"] === undefined || (isControlWireObject(value["build"]) && (value["build"]["dirty"] === undefined || typeof value["build"]["dirty"] === "boolean") && (typeof value["build"]["go_version"] === "string") && (typeof value["build"]["release"] === "string") && (value["build"]["revision"] === undefined || (typeof value["build"]["revision"] === "string")) && (value["build"]["source_sha256"] === undefined || (typeof value["build"]["source_sha256"] === "string")))) && (typeof value["campaign_id"] === "string") && (value["completion_reason"] === undefined || (typeof value["completion_reason"] === "string")) && Number.isSafeInteger(value["config_version"]) && (value["corpus_sha256"] === undefined || (typeof value["corpus_sha256"] === "string")) && (typeof value["created_at"] === "string" && Number.isFinite(Date.parse(value["created_at"]))) && (isControlWireObject(value["execution"]) && (isControlWireObject(value["execution"]["adaptive_rate"]) && typeof value["execution"]["adaptive_rate"]["ceiling_rps"] === "number" && Number.isFinite(value["execution"]["adaptive_rate"]["ceiling_rps"]) && Number.isSafeInteger(value["execution"]["adaptive_rate"]["control_samples"]) && typeof value["execution"]["adaptive_rate"]["current_rps"] === "number" && Number.isFinite(value["execution"]["adaptive_rate"]["current_rps"]) && typeof value["execution"]["adaptive_rate"]["enabled"] === "boolean" && (value["execution"]["adaptive_rate"]["last_reason"] === undefined || (typeof value["execution"]["adaptive_rate"]["last_reason"] === "string")) && Number.isSafeInteger(value["execution"]["adaptive_rate"]["overload_signals"]) && (value["execution"]["adaptive_rate"]["pause_until"] === undefined || (typeof value["execution"]["adaptive_rate"]["pause_until"] === "string")) && Number.isSafeInteger(value["execution"]["adaptive_rate"]["recoveries"]) && Number.isSafeInteger(value["execution"]["adaptive_rate"]["reductions"])) && (isControlWireObject(value["execution"]["artifacts"]) && Number.isSafeInteger(value["execution"]["artifacts"]["accepted"]) && typeof value["execution"]["artifacts"]["available"] === "boolean" && Number.isSafeInteger(value["execution"]["artifacts"]["batches"]) && typeof value["execution"]["artifacts"]["closed"] === "boolean" && Number.isSafeInteger(value["execution"]["artifacts"]["failed"]) && Number.isSafeInteger(value["execution"]["artifacts"]["limit_bytes"]) && Number.isSafeInteger(value["execution"]["artifacts"]["limit_files"]) && Number.isSafeInteger(value["execution"]["artifacts"]["peak_batch"]) && Number.isSafeInteger(value["execution"]["artifacts"]["peak_pending"]) && Number.isSafeInteger(value["execution"]["artifacts"]["peak_pending_bytes"]) && Number.isSafeInteger(value["execution"]["artifacts"]["pending"]) && Number.isSafeInteger(value["execution"]["artifacts"]["pending_bytes"]) && Number.isSafeInteger(value["execution"]["artifacts"]["published"]) && Number.isSafeInteger(value["execution"]["artifacts"]["rejected"]) && Number.isSafeInteger(value["execution"]["artifacts"]["waits"])) && typeof value["execution"]["available"] === "boolean" && (isControlWireObject(value["execution"]["corpus"]) && typeof value["execution"]["corpus"]["available"] === "boolean" && Number.isSafeInteger(value["execution"]["corpus"]["cache_hits"]) && Number.isSafeInteger(value["execution"]["corpus"]["cache_limit_bytes"]) && Number.isSafeInteger(value["execution"]["corpus"]["cached_bytes"]) && Number.isSafeInteger(value["execution"]["corpus"]["cached_sessions"]) && typeof value["execution"]["corpus"]["closed"] === "boolean" && Number.isSafeInteger(value["execution"]["corpus"]["exchanges"]) && Number.isSafeInteger(value["execution"]["corpus"]["loads"]) && Number.isSafeInteger(value["execution"]["corpus"]["peak_cached_bytes"]) && Number.isSafeInteger(value["execution"]["corpus"]["sessions"]) && Number.isSafeInteger(value["execution"]["corpus"]["snapshot_bytes"]) && Number.isSafeInteger(value["execution"]["corpus"]["waits"])) && (value["execution"]["ml"] === undefined || (isControlWireObject(value["execution"]["ml"]) && Number.isSafeInteger(value["execution"]["ml"]["cache_hits"]) && Number.isSafeInteger(value["execution"]["ml"]["control_requests"]) && (isControlWireObject(value["execution"]["ml"]["embeddings"]) && Number.isSafeInteger(value["execution"]["ml"]["embeddings"]["anomalies"]) && Number.isSafeInteger(value["execution"]["ml"]["embeddings"]["evaluated"]) && (value["execution"]["ml"]["embeddings"]["last_reason_code"] === undefined || (typeof value["execution"]["ml"]["embeddings"]["last_reason_code"] === "string")) && (typeof value["execution"]["ml"]["embeddings"]["last_state"] === "string") && ((isControlWireObject(value["execution"]["ml"]["embeddings"]["states"]) && Object.values(value["execution"]["ml"]["embeddings"]["states"]).every(item => Number.isSafeInteger(item))) || value["execution"]["ml"]["embeddings"]["states"] === null)) && typeof value["execution"]["ml"]["enabled"] === "boolean" && Number.isSafeInteger(value["execution"]["ml"]["fits"]) && (isControlWireObject(value["execution"]["ml"]["isolation_forest"]) && Number.isSafeInteger(value["execution"]["ml"]["isolation_forest"]["anomalies"]) && Number.isSafeInteger(value["execution"]["ml"]["isolation_forest"]["evaluated"]) && (value["execution"]["ml"]["isolation_forest"]["last_reason_code"] === undefined || (typeof value["execution"]["ml"]["isolation_forest"]["last_reason_code"] === "string")) && (typeof value["execution"]["ml"]["isolation_forest"]["last_state"] === "string") && ((isControlWireObject(value["execution"]["ml"]["isolation_forest"]["states"]) && Object.values(value["execution"]["ml"]["isolation_forest"]["states"]).every(item => Number.isSafeInteger(item))) || value["execution"]["ml"]["isolation_forest"]["states"] === null)))) && Number.isSafeInteger(value["execution"]["mutation_attempts"]) && Number.isSafeInteger(value["execution"]["mutation_errors"]) && Number.isSafeInteger(value["execution"]["mutations_applied"]) && Number.isSafeInteger(value["execution"]["mutations_skipped"]) && Number.isSafeInteger(value["execution"]["request_errors"]) && Number.isSafeInteger(value["execution"]["requests_attempted"]) && Number.isSafeInteger(value["execution"]["requests_rejected"]) && Number.isSafeInteger(value["execution"]["requests_sent"]) && Number.isSafeInteger(value["execution"]["requests_unsent"]) && Number.isSafeInteger(value["execution"]["response_read_errors"]) && Number.isSafeInteger(value["execution"]["responses_received"]) && (isControlWireObject(value["execution"]["state_exploration"]) && Number.isSafeInteger(value["execution"]["state_exploration"]["abandoned"]) && typeof value["execution"]["state_exploration"]["enabled"] === "boolean" && typeof value["execution"]["state_exploration"]["exhausted"] === "boolean" && Number.isSafeInteger(value["execution"]["state_exploration"]["in_flight"]) && Number.isSafeInteger(value["execution"]["state_exploration"]["incomplete"]) && typeof value["execution"]["state_exploration"]["limit_reached"] === "boolean" && Number.isSafeInteger(value["execution"]["state_exploration"]["models"]) && Number.isSafeInteger(value["execution"]["state_exploration"]["observed"]) && Number.isSafeInteger(value["execution"]["state_exploration"]["recorded_transitions"]) && Number.isSafeInteger(value["execution"]["state_exploration"]["scheduled"]) && Number.isSafeInteger(value["execution"]["state_exploration"]["states"]) && Number.isSafeInteger(value["execution"]["state_exploration"]["successful"]) && Number.isSafeInteger(value["execution"]["state_exploration"]["transitions"]) && Number.isSafeInteger(value["execution"]["state_exploration"]["unsupported_models"])) && Number.isSafeInteger(value["execution"]["tasks_attempted"]) && Number.isSafeInteger(value["execution"]["tasks_completed"]) && Number.isSafeInteger(value["execution"]["tasks_failed"]) && Number.isSafeInteger(value["execution"]["tasks_generated"]) && Number.isSafeInteger(value["execution"]["tasks_skipped"]) && (value["execution"]["trends"] === undefined || (isControlWireObject(value["execution"]["trends"]) && typeof value["execution"]["trends"]["alpha"] === "number" && Number.isFinite(value["execution"]["trends"]["alpha"]) && Number.isSafeInteger(value["execution"]["trends"]["dropped_scopes"]) && typeof value["execution"]["trends"]["enabled"] === "boolean" && Number.isSafeInteger(value["execution"]["trends"]["epoch"]) && Number.isSafeInteger(value["execution"]["trends"]["ignored"]) && (typeof value["execution"]["trends"]["method"] === "string") && Number.isSafeInteger(value["execution"]["trends"]["observations"]) && Number.isSafeInteger(value["execution"]["trends"]["recoveries"]) && ((Array.isArray(value["execution"]["trends"]["scopes"]) && value["execution"]["trends"]["scopes"].every(item => (isControlWireObject(item) && typeof item["baseline_error_rate"] === "number" && Number.isFinite(item["baseline_error_rate"]) && typeof item["baseline_ms"] === "number" && Number.isFinite(item["baseline_ms"]) && typeof item["baseline_stddev_ms"] === "number" && Number.isFinite(item["baseline_stddev_ms"]) && typeof item["error_ewma"] === "number" && Number.isFinite(item["error_ewma"]) && typeof item["error_limit"] === "number" && Number.isFinite(item["error_limit"]) && typeof item["errors_active"] === "boolean" && typeof item["latency_active"] === "boolean" && typeof item["latency_ewma_ms"] === "number" && Number.isFinite(item["latency_ewma_ms"]) && typeof item["latency_limit_ms"] === "number" && Number.isFinite(item["latency_limit_ms"]) && (typeof item["phase"] === "string") && Number.isSafeInteger(item["samples"]) && (typeof item["scope"] === "string")))) || value["execution"]["trends"]["scopes"] === null) && Number.isSafeInteger(value["execution"]["trends"]["signals"]) && Number.isSafeInteger(value["execution"]["trends"]["warmup"]))) && (value["execution"]["visualization"] === undefined || (isControlWireObject(value["execution"]["visualization"]) && typeof value["execution"]["visualization"]["available"] === "boolean" && ((Array.isArray(value["execution"]["visualization"]["endpoints"]) && value["execution"]["visualization"]["endpoints"].every(item => (isControlWireObject(item) && Number.isSafeInteger(item["errors"]) && Number.isSafeInteger(item["findings"]) && (typeof item["method"] === "string") && Number.isSafeInteger(item["mutations_applied"]) && (typeof item["path"] === "string") && Number.isSafeInteger(item["requests_sent"])))) || value["execution"]["visualization"]["endpoints"] === null) && typeof value["execution"]["visualization"]["endpoints_truncated"] === "boolean" && Number.isSafeInteger(value["execution"]["visualization"]["findings_total"]) && typeof value["execution"]["visualization"]["history_truncated"] === "boolean" && ((Array.isArray(value["execution"]["visualization"]["latency"]) && value["execution"]["visualization"]["latency"].every(item => (isControlWireObject(item) && Number.isSafeInteger(item["count"]) && (typeof item["label"] === "string") && (item["upper_bound_ms"] === undefined || Number.isSafeInteger(item["upper_bound_ms"]))))) || value["execution"]["visualization"]["latency"] === null) && Number.isSafeInteger(value["execution"]["visualization"]["latency_samples"]) && Number.isSafeInteger(value["execution"]["visualization"]["latency_sum_ms"]) && ((Array.isArray(value["execution"]["visualization"]["points"]) && value["execution"]["visualization"]["points"].every(item => (isControlWireObject(item) && (typeof item["at"] === "string" && Number.isFinite(Date.parse(item["at"]))) && typeof item["findings_per_sec"] === "number" && Number.isFinite(item["findings_per_sec"]) && Number.isSafeInteger(item["findings_total"]) && typeof item["interval_seconds"] === "number" && Number.isFinite(item["interval_seconds"]) && Number.isSafeInteger(item["requests_sent"]) && typeof item["tests_per_sec"] === "number" && Number.isFinite(item["tests_per_sec"]) && Number.isSafeInteger(item["tests_total"])))) || value["execution"]["visualization"]["points"] === null) && Number.isSafeInteger(value["execution"]["visualization"]["request_errors"]) && Number.isSafeInteger(value["execution"]["visualization"]["requests_sent"]) && (typeof value["execution"]["visualization"]["run_started_at"] === "string" && Number.isFinite(Date.parse(value["execution"]["visualization"]["run_started_at"]))) && ((Array.isArray(value["execution"]["visualization"]["status_codes"]) && value["execution"]["visualization"]["status_codes"].every(item => (isControlWireObject(item) && Number.isSafeInteger(item["count"]) && Number.isSafeInteger(item["status"])))) || value["execution"]["visualization"]["status_codes"] === null) && Number.isSafeInteger(value["execution"]["visualization"]["tests_total"]) && (typeof value["execution"]["visualization"]["updated_at"] === "string" && Number.isFinite(Date.parse(value["execution"]["visualization"]["updated_at"]))) && Number.isSafeInteger(value["execution"]["visualization"]["version"])))) && Number.isSafeInteger(value["findings_total"]) && (value["finished_at"] === undefined || (typeof value["finished_at"] === "string" && Number.isFinite(Date.parse(value["finished_at"])))) && (typeof value["id"] === "string") && (value["inputs_expire_at"] === undefined || (typeof value["inputs_expire_at"] === "string" && Number.isFinite(Date.parse(value["inputs_expire_at"])))) && typeof value["inputs_retained"] === "boolean" && Number.isSafeInteger(value["observed_findings"]) && ((Array.isArray(value["recording_ids"]) && value["recording_ids"].every(item => (typeof item === "string"))) || value["recording_ids"] === null) && (typeof value["seed"] === "string" && new RegExp("^-?[0-9]+$").test(value["seed"])) && (value["source_run_id"] === undefined || (typeof value["source_run_id"] === "string")) && (value["started_at"] === undefined || (typeof value["started_at"] === "string" && Number.isFinite(Date.parse(value["started_at"])))) && (value["status"] === "CREATED" || value["status"] === "STARTING" || value["status"] === "RUNNING" || value["status"] === "STOPPING" || value["status"] === "STOPPED" || value["status"] === "FINISHED" || value["status"] === "FAILED") && Number.isSafeInteger(value["tests_done"]));
}

export function isReproductionResult(value: unknown): value is ReproductionResult {
    return (isControlWireObject(value) && Number.isSafeInteger(value["completed_runs"]) && (value["error_code"] === undefined || (typeof value["error_code"] === "string")) && Number.isSafeInteger(value["healthy_controls"]) && Number.isSafeInteger(value["matched_runs"]) && Number.isSafeInteger(value["runs"]) && (value["samples"] === undefined || (Array.isArray(value["samples"]) && value["samples"].every(item => (isControlWireObject(item) && (item["body_sha256"] === undefined || (typeof item["body_sha256"] === "string")) && (item["http_status"] === undefined || Number.isSafeInteger(item["http_status"])) && (item["matched"] === undefined || typeof item["matched"] === "boolean") && Number.isSafeInteger(item["observed_ms"]) && (typeof item["outcome"] === "string") && (typeof item["role"] === "string") && Number.isSafeInteger(item["run"]))))) && (typeof value["verdict"] === "string"));
}

export function isFindingOccurrence(value: unknown): value is FindingOccurrence {
    return (isControlWireObject(value) && (typeof value["campaign_id"] === "string") && (typeof value["finding_id"] === "string") && (typeof value["first_seen_at"] === "string" && Number.isFinite(Date.parse(value["first_seen_at"]))) && (typeof value["run_id"] === "string"));
}

export function isOperation(value: unknown): value is Operation {
    return (isControlWireObject(value) && (typeof value["created_at"] === "string" && Number.isFinite(Date.parse(value["created_at"]))) && (value["error_code"] === undefined || (typeof value["error_code"] === "string")) && (typeof value["id"] === "string") && (typeof value["kind"] === "string") && (value["resource_id"] === undefined || (typeof value["resource_id"] === "string")) && (value["result"] === undefined || true) && (value["run_id"] === undefined || (typeof value["run_id"] === "string")) && (typeof value["status"] === "string") && (typeof value["updated_at"] === "string" && Number.isFinite(Date.parse(value["updated_at"]))));
}

export function isAPIError(value: unknown): value is APIError {
    return (isControlWireObject(value) && (typeof value["error"] === "string") && (value["fields"] === undefined || (Array.isArray(value["fields"]) && value["fields"].every(item => (isControlWireObject(item) && (typeof item["field"] === "string") && (typeof item["message"] === "string"))))) && (typeof value["message"] === "string") && (typeof value["request_id"] === "string"));
}

export function isAddedRecordingsView(value: unknown): value is AddedRecordingsView {
    return (isControlWireObject(value) && Number.isSafeInteger(value["added"]));
}

export function isDeletedRecordingsView(value: unknown): value is DeletedRecordingsView {
    return (isControlWireObject(value) && Number.isSafeInteger(value["deleted"]));
}

export function isMessageView(value: unknown): value is MessageView {
    return (isControlWireObject(value) && (typeof value["message"] === "string"));
}

export function isImportResult(value: unknown): value is ImportResult {
    return (isControlWireObject(value) && (value["errors"] === undefined || (Array.isArray(value["errors"]) && value["errors"].every(item => (typeof item === "string")))) && Number.isSafeInteger(value["failed"]) && (value["filtered"] === undefined || Number.isSafeInteger(value["filtered"])) && Number.isSafeInteger(value["imported"]) && ((Array.isArray(value["session_ids"]) && value["session_ids"].every(item => (typeof item === "string"))) || value["session_ids"] === null) && Number.isSafeInteger(value["skipped"]) && ((Array.isArray(value["skipped_session_ids"]) && value["skipped_session_ids"].every(item => (typeof item === "string"))) || value["skipped_session_ids"] === null) && (value["source_entries"] === undefined || Number.isSafeInteger(value["source_entries"])) && (value["source_version"] === undefined || (typeof value["source_version"] === "string")) && Number.isSafeInteger(value["total"]));
}

export function isReproductionAcceptedView(value: unknown): value is ReproductionAcceptedView {
    return (isControlWireObject(value) && (typeof value["enqueued_at"] === "string" && Number.isFinite(Date.parse(value["enqueued_at"]))) && (typeof value["finding_id"] === "string") && (typeof value["reproduce_status"] === "string") && Number.isSafeInteger(value["runs"]));
}

export function isTLSView(value: unknown): value is TLSView {
    return (isControlWireObject(value) && typeof value["disable_session_tickets"] === "boolean" && (typeof value["handshake_timeout"] === "string") && (typeof value["min_version"] === "string"));
}

export const llmAnalysisFields = {
    "analyzed_at": (value: unknown): value is LLMAnalysis["analyzed_at"] => (typeof value === "string" && Number.isFinite(Date.parse(value))),
    "classification": (value: unknown): value is LLMAnalysis["classification"] => (typeof value === "string"),
    "confidence": (value: unknown): value is LLMAnalysis["confidence"] => typeof value === "number" && Number.isFinite(value),
    "description": (value: unknown): value is LLMAnalysis["description"] => (typeof value === "string"),
    "exploitability": (value: unknown): value is LLMAnalysis["exploitability"] => (typeof value === "string"),
    "model_used": (value: unknown): value is LLMAnalysis["model_used"] => (typeof value === "string"),
    "remediation": (value: unknown): value is LLMAnalysis["remediation"] => (typeof value === "string"),
    "root_cause": (value: unknown): value is LLMAnalysis["root_cause"] => (value === undefined || (isControlWireObject(value) && typeof value["advisory"] === "boolean" && (typeof value["category"] === "string") && typeof value["confidence"] === "number" && Number.isFinite(value["confidence"]) && ((Array.isArray(value["evidence"]) && value["evidence"].every(item => (isControlWireObject(item) && (typeof item["marker"] === "string") && (typeof item["source"] === "string")))) || value["evidence"] === null) && ((Array.isArray(value["limitations"]) && value["limitations"].every(item => (typeof item === "string"))) || value["limitations"] === null) && Number.isSafeInteger(value["schema_version"]) && (typeof value["state"] === "string") && (typeof value["summary"] === "string"))),
    "severity": (value: unknown): value is LLMAnalysis["severity"] => (value === "CRITICAL" || value === "HIGH" || value === "MEDIUM" || value === "LOW" || value === "INFO"),
};

export const anomalyConfigFields = {
    "detect_5xx": (value: unknown): value is AnomalyConfig["detect_5xx"] => typeof value === "boolean",
    "detect_connection_resets": (value: unknown): value is AnomalyConfig["detect_connection_resets"] => typeof value === "boolean",
    "detect_diff": (value: unknown): value is AnomalyConfig["detect_diff"] => typeof value === "boolean",
    "detect_header_changes": (value: unknown): value is AnomalyConfig["detect_header_changes"] => typeof value === "boolean",
    "detect_redirects": (value: unknown): value is AnomalyConfig["detect_redirects"] => typeof value === "boolean",
    "detect_reflections": (value: unknown): value is AnomalyConfig["detect_reflections"] => typeof value === "boolean",
    "detect_response_size": (value: unknown): value is AnomalyConfig["detect_response_size"] => typeof value === "boolean",
    "detect_status_code_changes": (value: unknown): value is AnomalyConfig["detect_status_code_changes"] => typeof value === "boolean",
    "diff_ignore_json_paths": (value: unknown): value is AnomalyConfig["diff_ignore_json_paths"] => (value === undefined || (Array.isArray(value) && value.every(item => (typeof item === "string")))),
    "latency_min_delta_ms": (value: unknown): value is AnomalyConfig["latency_min_delta_ms"] => (value === undefined || Number.isSafeInteger(value)),
    "latency_min_ms": (value: unknown): value is AnomalyConfig["latency_min_ms"] => (value === undefined || Number.isSafeInteger(value)),
    "latency_multiplier": (value: unknown): value is AnomalyConfig["latency_multiplier"] => typeof value === "number" && Number.isFinite(value),
    "reflection_marker": (value: unknown): value is AnomalyConfig["reflection_marker"] => (value === undefined || (typeof value === "string")),
    "regex_patterns": (value: unknown): value is AnomalyConfig["regex_patterns"] => (value === undefined || (Array.isArray(value) && value.every(item => (typeof item === "string")))),
    "response_size_min_delta": (value: unknown): value is AnomalyConfig["response_size_min_delta"] => (value === undefined || Number.isSafeInteger(value)),
    "response_size_percent": (value: unknown): value is AnomalyConfig["response_size_percent"] => (value === undefined || typeof value === "number" && Number.isFinite(value)),
    "response_size_stddev": (value: unknown): value is AnomalyConfig["response_size_stddev"] => (value === undefined || typeof value === "number" && Number.isFinite(value)),
    "status_code_blacklist": (value: unknown): value is AnomalyConfig["status_code_blacklist"] => (value === undefined || (Array.isArray(value) && value.every(item => Number.isSafeInteger(item)))),
    "status_code_whitelist": (value: unknown): value is AnomalyConfig["status_code_whitelist"] => (value === undefined || (Array.isArray(value) && value.every(item => Number.isSafeInteger(item)))),
};

export const configResponseFields = {
    "api_address": (value: unknown): value is ConfigResponse["api_address"] => (typeof value === "string"),
    "artifact_dir": (value: unknown): value is ConfigResponse["artifact_dir"] => (typeof value === "string"),
    "cert_cache": (value: unknown): value is ConfigResponse["cert_cache"] => (isControlWireObject(value) && (typeof value["cert_dir"] === "string") && Number.isSafeInteger(value["max_entries"]) && typeof value["memory_only"] === "boolean"),
    "database_uri": (value: unknown): value is ConfigResponse["database_uri"] => (typeof value === "string"),
    "llm": (value: unknown): value is ConfigResponse["llm"] => (isControlWireObject(value) && (typeof value["api_key"] === "string") && (typeof value["base_url"] === "string") && (typeof value["context_preflight"] === "string") && Number.isSafeInteger(value["context_tokens"]) && typeof value["enabled"] === "boolean" && (typeof value["managed_model"] === "string") && Number.isSafeInteger(value["max_tokens"]) && (typeof value["mode"] === "string") && (typeof value["model"] === "string") && (typeof value["provider"] === "string") && (typeof value["response_format"] === "string") && (typeof value["timeout"] === "string")),
    "max_body_bytes": (value: unknown): value is ConfigResponse["max_body_bytes"] => Number.isSafeInteger(value),
    "proxy_address": (value: unknown): value is ConfigResponse["proxy_address"] => (typeof value === "string"),
    "req_timeout": (value: unknown): value is ConfigResponse["req_timeout"] => (typeof value === "string"),
    "revision": (value: unknown): value is ConfigResponse["revision"] => (typeof value === "string"),
    "rps": (value: unknown): value is ConfigResponse["rps"] => Number.isSafeInteger(value),
    "runtime": (value: unknown): value is ConfigResponse["runtime"] => (isControlWireObject(value) && Number.isSafeInteger(value["max_workers"]) && Number.isSafeInteger(value["rps"])),
    "shutdown_timeout": (value: unknown): value is ConfigResponse["shutdown_timeout"] => (typeof value === "string"),
    "tls": (value: unknown): value is ConfigResponse["tls"] => (isControlWireObject(value) && typeof value["disable_session_tickets"] === "boolean" && (typeof value["handshake_timeout"] === "string") && (typeof value["min_version"] === "string")),
    "tls_skip_verify": (value: unknown): value is ConfigResponse["tls_skip_verify"] => typeof value === "boolean",
    "workers": (value: unknown): value is ConfigResponse["workers"] => Number.isSafeInteger(value),
};

export const certCacheFields = {
    "cert_dir": (value: unknown): value is CertCacheView["cert_dir"] => (typeof value === "string"),
    "max_entries": (value: unknown): value is CertCacheView["max_entries"] => Number.isSafeInteger(value),
    "memory_only": (value: unknown): value is CertCacheView["memory_only"] => typeof value === "boolean",
};

export const llmViewFields = {
    "api_key": (value: unknown): value is LLMView["api_key"] => (typeof value === "string"),
    "base_url": (value: unknown): value is LLMView["base_url"] => (typeof value === "string"),
    "context_preflight": (value: unknown): value is LLMView["context_preflight"] => (typeof value === "string"),
    "context_tokens": (value: unknown): value is LLMView["context_tokens"] => Number.isSafeInteger(value),
    "enabled": (value: unknown): value is LLMView["enabled"] => typeof value === "boolean",
    "managed_model": (value: unknown): value is LLMView["managed_model"] => (typeof value === "string"),
    "max_tokens": (value: unknown): value is LLMView["max_tokens"] => Number.isSafeInteger(value),
    "mode": (value: unknown): value is LLMView["mode"] => (typeof value === "string"),
    "model": (value: unknown): value is LLMView["model"] => (typeof value === "string"),
    "provider": (value: unknown): value is LLMView["provider"] => (typeof value === "string"),
    "response_format": (value: unknown): value is LLMView["response_format"] => (typeof value === "string"),
    "timeout": (value: unknown): value is LLMView["timeout"] => (typeof value === "string"),
};

export const grpcCampaignFields = {
    "calls_issued": (value: unknown): value is GRPCCampaign["calls_issued"] => Number.isSafeInteger(value),
    "completion_reason": (value: unknown): value is GRPCCampaign["completion_reason"] => (value === undefined || (value === "COMPLETED" || value === "TEST_LIMIT" || value === "REQUEST_LIMIT" || value === "DURATION_LIMIT" || value === "USER_STOPPED" || value === "RUNTIME_SHUTDOWN" || value === "PROCESS_INTERRUPTED" || value === "CANCELED" || value === "EXECUTION_FAILED" || value === "STARTUP_FAILED" || value === "STORAGE_LIMIT")),
    "created_at": (value: unknown): value is GRPCCampaign["created_at"] => (typeof value === "string" && Number.isFinite(Date.parse(value))),
    "error_code": (value: unknown): value is GRPCCampaign["error_code"] => (value === undefined || (typeof value === "string")),
    "findings": (value: unknown): value is GRPCCampaign["findings"] => Number.isSafeInteger(value),
    "finished_at": (value: unknown): value is GRPCCampaign["finished_at"] => (value === undefined || (typeof value === "string" && Number.isFinite(Date.parse(value)))),
    "id": (value: unknown): value is GRPCCampaign["id"] => (typeof value === "string"),
    "max_rpcs": (value: unknown): value is GRPCCampaign["max_rpcs"] => Number.isSafeInteger(value),
    "method": (value: unknown): value is GRPCCampaign["method"] => (typeof value === "string"),
    "run": (value: unknown): value is GRPCCampaign["run"] => (value === undefined || (isControlWireObject(value) && (typeof value["algorithm_version"] === "string") && (value["build"] === undefined || (isControlWireObject(value["build"]) && (value["build"]["dirty"] === undefined || typeof value["build"]["dirty"] === "boolean") && (typeof value["build"]["go_version"] === "string") && (typeof value["build"]["release"] === "string") && (value["build"]["revision"] === undefined || (typeof value["build"]["revision"] === "string")) && (value["build"]["source_sha256"] === undefined || (typeof value["build"]["source_sha256"] === "string")))) && Number.isSafeInteger(value["config_version"]) && Number.isSafeInteger(value["confirm_runs"]) && Number.isSafeInteger(value["duration_sec"]) && (typeof value["id"] === "string") && Number.isSafeInteger(value["max_rpcs"]) && Number.isSafeInteger(value["max_tests"]) && ((Array.isArray(value["operators"]) && value["operators"].every(item => (typeof item === "string"))) || value["operators"] === null) && (value["recording_id"] === undefined || (typeof value["recording_id"] === "string")) && Number.isSafeInteger(value["request_bytes"]) && Number.isSafeInteger(value["request_messages"]) && Number.isSafeInteger(value["rps"]) && (typeof value["schema_digest"] === "string") && (typeof value["seed"] === "string" && new RegExp("^-?[0-9]+$").test(value["seed"])) && typeof value["stream"] === "boolean")),
    "schema_id": (value: unknown): value is GRPCCampaign["schema_id"] => (typeof value === "string"),
    "started_at": (value: unknown): value is GRPCCampaign["started_at"] => (value === undefined || (typeof value === "string" && Number.isFinite(Date.parse(value)))),
    "stats": (value: unknown): value is GRPCCampaign["stats"] => (isControlWireObject(value) && Number.isSafeInteger(value["attempts"]) && Number.isSafeInteger(value["headers_received"]) && Number.isSafeInteger(value["headers_sent"]) && Number.isSafeInteger(value["messages_received"]) && Number.isSafeInteger(value["messages_sent"]) && Number.isSafeInteger(value["retries_rejected"])),
    "status": (value: unknown): value is GRPCCampaign["status"] => (typeof value === "string"),
    "tests": (value: unknown): value is GRPCCampaign["tests"] => Number.isSafeInteger(value),
    "updated_at": (value: unknown): value is GRPCCampaign["updated_at"] => (typeof value === "string" && Number.isFinite(Date.parse(value))),
};

export const crawlJobFields = {
    "completed_at": (value: unknown): value is CrawlJob["completed_at"] => (value === undefined || (typeof value === "string" && Number.isFinite(Date.parse(value)))),
    "created_at": (value: unknown): value is CrawlJob["created_at"] => (typeof value === "string" && Number.isFinite(Date.parse(value))),
    "id": (value: unknown): value is CrawlJob["id"] => (typeof value === "string"),
    "messages": (value: unknown): value is CrawlJob["messages"] => (value === undefined || (Array.isArray(value) && value.every(item => (typeof item === "string")))),
    "mode": (value: unknown): value is CrawlJob["mode"] => (typeof value === "string"),
    "partial": (value: unknown): value is CrawlJob["partial"] => typeof value === "boolean",
    "recording_ids": (value: unknown): value is CrawlJob["recording_ids"] => ((Array.isArray(value) && value.every(item => (typeof item === "string"))) || value === null),
    "stats": (value: unknown): value is CrawlJob["stats"] => (isControlWireObject(value) && Number.isSafeInteger(value["discovered"]) && Number.isSafeInteger(value["errors"]) && Number.isSafeInteger(value["recorded"]) && Number.isSafeInteger(value["requests"]) && Number.isSafeInteger(value["skipped"]) && Number.isSafeInteger(value["visited"])),
    "status": (value: unknown): value is CrawlJob["status"] => (value === "QUEUED" || value === "RUNNING" || value === "STOPPING" || value === "STOPPED" || value === "FINISHED" || value === "FAILED"),
    "target_url": (value: unknown): value is CrawlJob["target_url"] => (typeof value === "string"),
    "updated_at": (value: unknown): value is CrawlJob["updated_at"] => (typeof value === "string" && Number.isFinite(Date.parse(value))),
};
