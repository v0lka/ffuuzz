import type { ResponseClusterItem, ResponseClusterRun } from "@/types/responseClusters";

// Local numerical receipts contain no HTTP bodies or model-generated output.
export const responseClusterRun: ResponseClusterRun = {
    run_id: "cluster-run-1", campaign_id: "campaign-1", schema_version: 1, algorithm_version: "tfidf-spherical-kmeans-v1", tokenizer_version: "unicode-letters-v1", source_kind: "finding_artifact_matched_responses",
    seed: 42, requested_clusters: 3, effective_clusters: 2, iterations: 2, status: "completed", created_at: "2026-10-17T12:00:00Z", input_sha256: "a".repeat(64), selected: 5, clustered: 3, excluded: 2, vocabulary_size: 12, vocabulary_limited: false,
    limitations: ["findings_only_cohort", "rarity_is_not_vulnerability", "raw_terms_not_retained", "real_labeled_quality_unverified", "excluded_observations"],
    clusters: [{ cluster_id: 0, size: 2, share: 2 / 3 }, { cluster_id: 1, size: 1, share: 1 / 3 }],
    limits: { max_findings: 200, max_body_bytes: 16384, max_artifact_bytes: 1048576, max_read_bytes: 33554432, max_terms: 1024, max_tokens_per_body: 2048, max_iterations: 16, timeout_seconds: 20 },
};
export const responseClusterItem: ResponseClusterItem = { finding_id: "finding-1", state: "clustered", artifact_id: "artifact-1", artifact_sha256: "b".repeat(64), source: "matched_response", exchange_index: 0, captured_bytes: 0, cluster_id: 0, distance: 0 };
export const insufficientClusterRun: ResponseClusterRun = { ...responseClusterRun, run_id: "insufficient-run", status: "insufficient_data", selected: 2, clustered: 0, excluded: 2, effective_clusters: 0, iterations: 0, clusters: [] };
