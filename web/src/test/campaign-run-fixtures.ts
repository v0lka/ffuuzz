import type { CampaignRun, ExecutionStats, ReproductionResult } from "@/types/control-api.generated";

// Complete execution wire fields mirror the backend contract; manual attempts stay separate.
export const runExecutionFixture: ExecutionStats = {
    "state_exploration": {
        "enabled": false,
        "models": 0,
        "unsupported_models": 0,
        "states": 0,
        "transitions": 0,
        "recorded_transitions": 0,
        "scheduled": 0,
        "observed": 0,
        "successful": 0,
        "incomplete": 0,
        "abandoned": 0,
        "in_flight": 0,
        "limit_reached": false,
        "exhausted": false
    },
    "artifacts": {
        "available": false,
        "closed": false,
        "limit_files": 0,
        "limit_bytes": 0,
        "accepted": 0,
        "published": 0,
        "failed": 0,
        "rejected": 0,
        "pending": 0,
        "pending_bytes": 0,
        "peak_pending": 0,
        "peak_pending_bytes": 0,
        "waits": 0,
        "batches": 0,
        "peak_batch": 0
    },
    "corpus": {
        "available": false,
        "closed": false,
        "sessions": 0,
        "exchanges": 0,
        "snapshot_bytes": 0,
        "cache_limit_bytes": 0,
        "cached_bytes": 0,
        "peak_cached_bytes": 0,
        "cached_sessions": 0,
        "loads": 0,
        "cache_hits": 0,
        "waits": 0
    },
    "adaptive_rate": {
        "enabled": false,
        "ceiling_rps": 0,
        "current_rps": 0,
        "reductions": 0,
        "recoveries": 0,
        "control_samples": 0,
        "overload_signals": 0
    },
    "available": true,
    "tasks_generated": 7,
    "tasks_attempted": 0,
    "tasks_completed": 5,
    "tasks_failed": 0,
    "tasks_skipped": 0,
    "mutation_attempts": 0,
    "mutations_applied": 0,
    "mutations_skipped": 0,
    "mutation_errors": 0,
    "requests_attempted": 0,
    "requests_sent": 11,
    "responses_received": 0,
    "request_errors": 1,
    "requests_unsent": 0,
    "response_read_errors": 0,
    "requests_rejected": 0
};
export const campaignRunFixture: CampaignRun = {
    id: "run-1", campaign_id: "campaign-1", status: "FINISHED", created_at: "2026-10-19T10:00:00Z", started_at: "2026-10-19T10:00:01Z", finished_at: "2026-10-19T10:01:00Z",
    seed: "9223372036854775807", config_version: 1, algorithm_version: "http-scheduler/1", corpus_sha256: "a".repeat(64), recording_ids: ["recording-1"], tests_done: 5, findings_total: 2, observed_findings: 3, execution: runExecutionFixture, completion_reason: "COMPLETED", inputs_retained: false,
};
export const reproductionFixture: ReproductionResult = {
    verdict: "unstable_control", runs: 3, completed_runs: 1, matched_runs: 0, healthy_controls: 0,
    samples: [{ run: 1, role: "control_before", outcome: "transport_error", observed_ms: 2 }, { run: 1, role: "candidate", outcome: "server_error", http_status: 500, observed_ms: 8, body_sha256: "b".repeat(64), matched: false }, { run: 1, role: "control_after", outcome: "response", http_status: 200, observed_ms: 3 }],
};
