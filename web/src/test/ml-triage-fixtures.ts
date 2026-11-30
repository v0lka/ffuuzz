import type { MLClassificationMetrics, MLTriageFeatureCoverage, MLTriageModelRecord, MLTriageRun, MLTriageRunItem, MLTriageSplitCounts } from "@/types/mlTriage";

// Synthetic public receipts exercise UI semantics without a trained or downloaded model.
export const triageCampaignID = "11111111-1111-4111-8111-111111111111";
export const triageModelID = "22222222-2222-4222-8222-222222222222";
export const triageRunID = "33333333-3333-4333-8333-333333333333";
export const triageFindingID = "44444444-4444-4444-8444-444444444444";
const split: MLTriageSplitCounts = { examples: 20, groups: 10, true_positive: 10, false_positive: 10, true_positive_groups: 5, false_positive_groups: 5, priority_examples: 12, priority_groups: 6, priority_levels: 3 };
export const triageMetrics: MLClassificationMetrics = { examples: 20, groups: 10, true_positive: 8, false_positive: 2, true_negative: 8, false_negative: 2, accuracy: 0.8, balanced_accuracy: 0.8, precision: 0, recall: 0.8, f1: 0.8, auroc: 0.85, average_precision: 0.82, brier: 0.16 };
export const triageModelFixture: MLTriageModelRecord = {
    model_id: triageModelID, campaign_id: triageCampaignID, created_at: "2026-10-18T08:00:00Z", model_digest: "a".repeat(64), training_campaign_ids: [triageCampaignID],
    summary: { schema_version: 1, feature_schema_version: 1, algorithm_version: "triage-rf-pairwise-v1", state: "ready", advisory: true, label_source: "human_review", dataset_sha256: "b".repeat(64), model_digest: "a".repeat(64), config: { seed: 0, trees: 32, max_depth: 6, rank_iterations: 100 }, samples: { input_examples: 60, duplicates_removed: 0, train: split, validation: split, test: split },
        classifier: { state: "ready", algorithm_version: "human-fp-random-forest-v1", train_samples: 20, validation: triageMetrics, test: triageMetrics, validation_baseline: { ...triageMetrics, accuracy: 0.5, precision: undefined }, test_baseline: { ...triageMetrics, accuracy: 0.5 } },
        ranker: { state: "ready", algorithm_version: "human-priority-pairwise-v1", train_samples: 12, train_pairs: 20, validation: { examples: 12, groups: 6, comparable_pairs: 8, ndcg_at_10: 0.9, pairwise_accuracy: 0.8, baseline_ndcg_at_10: 0.6, baseline_pairwise_accuracy: 0.5 } },
        limitations: ["advisory_only", "real_labeled_quality_unverified", "uncalibrated_false_positive_score"] },
};
export const triageRunFixture: MLTriageRun = { run_id: triageRunID, campaign_id: triageCampaignID, model_id: triageModelID, model_digest: triageModelFixture.model_digest, created_at: "2026-10-18T08:01:00Z", advisory: true, selected: 2, scored: 1, excluded: 1, status: "completed", input_sha256: "c".repeat(64), clustering_state: "disabled", limitations: ["real_labeled_quality_unverified", "training_members_are_in_sample"] };
export const triageItemFixture: MLTriageRunItem = { finding_id: triageFindingID, input_sha256: "d".repeat(64), state: "scored", cluster_state: "disabled", training_member: true, rank: 1,
    prediction: { schema_version: 1, feature_schema_version: 1, advisory: true, model_digest: triageModelFixture.model_digest, input_sha256: "d".repeat(64), classifier: { state: "ready", false_positive_score: 0, predicted_label: "true_positive" }, ranker: { state: "ready", priority_score: 0 }, limitations: ["real_labeled_quality_unverified"] } };

// Coverage uses post-dedup split sizes, independently of missing measurements.
const present = { endpoint_pattern: 10, mutation_type: 10, baseline_latency_correlation: 5, baseline_body_correlation: 0, baseline_latency_pairs: 10, baseline_body_pairs: 10, reproducibility_rate: 8, reproduction_completed_runs: 8, reproduction_matched_runs: 8 };
export const triageCoverageFixture: MLTriageFeatureCoverage = {
    train: { legacy_examples: 10, current_examples: 10, present },
    validation: { legacy_examples: 20, current_examples: 0, present: { endpoint_pattern: 0, mutation_type: 0, baseline_latency_correlation: 0, baseline_body_correlation: 0, baseline_latency_pairs: 0, baseline_body_pairs: 0, reproducibility_rate: 0, reproduction_completed_runs: 0, reproduction_matched_runs: 0 } },
    test: { legacy_examples: 10, current_examples: 10, present },
};
export const triageV2ModelFixture: MLTriageModelRecord = { ...triageModelFixture, model_id: "55555555-5555-4555-8555-555555555555", summary: { ...triageModelFixture.summary, feature_schema_version: 2, algorithm_version: "triage-rf-pairwise-v2", feature_coverage: triageCoverageFixture } };
