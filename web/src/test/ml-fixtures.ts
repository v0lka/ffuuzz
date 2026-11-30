import type { MLCapabilities, MLExecutionStats, MLScore } from "@/types/ml";
import type { Finding } from "@/types/api";
import { findingFixture } from "./finding-fixtures";

export const mlCapabilities: MLCapabilities = {
    schema_version: 1, advisory: true,
    isolation_forest: { available: true, algorithm_version: "iforest-v1", feature_schema_version: 1, min_samples: 32, max_samples: 128, trees: 64, subsample: 64 },
    embeddings: { provider: "llama.cpp", enabled: true, available: true, state: "ready", model: "qwen3-embedding-0.6b-q8_0", model_digest: "b".repeat(64), dimension: 1024 },
    limits: { max_body_bytes: 8192, max_batch: 16, max_cache_entries: 32, fit_timeout_seconds: 30, provider_timeout_seconds: 10 },
};
export const mlScore: MLScore = {
    detector: "isolation_forest", state: "ready", score: 0.83, threshold: 0.65, algorithm_version: "iforest-v1", feature_schema_version: 1,
    seed: 0, samples: 64, scope_sha256: "a".repeat(64), input_sha256: "c".repeat(64), measured_at: "2026-10-17T10:00:00Z", expires_at: "2026-10-17T10:05:00Z", limitations: ["advisory_only", "real_labeled_quality_unverified"],
};
export const mlFinding: Finding = { ...findingFixture, type: "ISOLATION_FOREST_ANOMALY", severity: "INFO", minimized: false, details: { ml: mlScore } };
export const mlStats: MLExecutionStats = {
    enabled: true, control_requests: 64, cache_hits: 0, fits: 1,
    isolation_forest: { evaluated: 20, anomalies: 3, last_state: "ready", states: { ready: 20, degenerate: 1 } },
    embeddings: { evaluated: 0, anomalies: 0, last_state: "unavailable", states: { unavailable: 20, budget_exhausted: 2 } },
};
