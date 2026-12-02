import type { AdditionalFeatureName } from "./features";

// Public receipts only; fitted encoders, forests and weights never enter the UI.
export interface MLTriageTrainConfig {
    seed: number;
    trees: number;
    max_depth: number;
    rank_iterations: number;
}
export interface MLTriageTrainingInput {
    training_campaign_ids?: string[];
    config?: MLTriageTrainConfig;
}
export interface MLTriageSplitCounts {
    examples: number;
    groups: number;
    true_positive: number;
    false_positive: number;
    true_positive_groups: number;
    false_positive_groups: number;
    priority_examples: number;
    priority_groups: number;
    priority_levels: number;
}
export interface MLTriageDatasetCounts {
    input_examples: number;
    duplicates_removed: number;
    train: MLTriageSplitCounts;
    validation: MLTriageSplitCounts;
    test: MLTriageSplitCounts;
}
export interface MLTriageSplitFeatureCoverage {
    legacy_examples: number;
    current_examples: number;
    present: Record<AdditionalFeatureName, number>;
}
export interface MLTriageFeatureCoverage {
    train: MLTriageSplitFeatureCoverage;
    validation: MLTriageSplitFeatureCoverage;
    test: MLTriageSplitFeatureCoverage;
}
export interface MLClassificationMetrics {
    examples: number;
    groups: number;
    true_positive: number;
    false_positive: number;
    true_negative: number;
    false_negative: number;
    accuracy: number;
    balanced_accuracy: number;
    precision?: number;
    recall: number;
    f1: number;
    auroc: number;
    average_precision: number;
    brier: number;
}
export interface MLRankingMetrics {
    examples: number;
    groups: number;
    comparable_pairs: number;
    ndcg_at_10: number;
    pairwise_accuracy: number;
    baseline_ndcg_at_10: number;
    baseline_pairwise_accuracy: number;
}
export interface MLTriageClassifierSummary {
    state: string;
    reason_code?: string;
    algorithm_version: string;
    train_samples: number;
    validation?: MLClassificationMetrics;
    test?: MLClassificationMetrics;
    validation_baseline?: MLClassificationMetrics;
    test_baseline?: MLClassificationMetrics;
}
export interface MLTriageRankerSummary {
    state: string;
    reason_code?: string;
    algorithm_version: string;
    train_samples: number;
    train_pairs: number;
    validation?: MLRankingMetrics;
    test?: MLRankingMetrics;
}
export interface MLTriageSummary {
    schema_version: number;
    feature_schema_version: number;
    algorithm_version: string;
    state: string;
    advisory: true;
    label_source: string;
    dataset_sha256: string;
    model_digest: string;
    config: MLTriageTrainConfig;
    samples: MLTriageDatasetCounts;
    classifier: MLTriageClassifierSummary;
    ranker: MLTriageRankerSummary;
    limitations: string[];
    feature_coverage?: MLTriageFeatureCoverage;
}
export interface MLTriageModelRecord {
    model_id: string;
    campaign_id: string;
    created_at: string;
    model_digest: string;
    training_campaign_ids: string[];
    summary: MLTriageSummary;
}
export interface MLTriageClusterConfig {
    epsilon: number;
    min_samples: number;
}
export interface MLTriageRunInput {
    model_id: string;
    finding_ids?: string[];
    cluster?: MLTriageClusterConfig;
}
export interface MLTriageClassifierPrediction {
    state: string;
    reason_code?: string;
    false_positive_score?: number;
    predicted_label?: string;
}
export interface MLTriageRankerPrediction {
    state: string;
    reason_code?: string;
    priority_score?: number;
}
export interface MLTriagePrediction {
    schema_version: number;
    feature_schema_version: number;
    advisory: true;
    model_digest: string;
    input_sha256: string;
    classifier: MLTriageClassifierPrediction;
    ranker: MLTriageRankerPrediction;
    limitations: string[];
}
export interface MLTriageRunItem {
    finding_id: string;
    input_sha256?: string;
    state: string;
    reason_code?: string;
    prediction?: MLTriagePrediction;
    cluster_id?: number;
    cluster_core?: boolean;
    cluster_state: string;
    cluster_reason?: string;
    training_member: boolean;
    rank?: number;
}
export interface MLDBSCANResult {
    schema_version: number;
    algorithm_version: string;
    state: string;
    reason_code?: string;
    epsilon: number;
    min_samples: number;
    dimension: number;
    assignments: number[] | null;
    core: boolean[] | null;
    sizes: number[] | null;
    clusters: number;
    noise: number;
}
export interface MLTriageRun {
    run_id: string;
    campaign_id: string;
    model_id: string;
    model_digest: string;
    created_at: string;
    advisory: true;
    selected: number;
    scored: number;
    excluded: number;
    status: string;
    input_sha256: string;
    clustering_state: string;
    clustering_reason?: string;
    clustering_identity?: { model: string; model_digest: string; dimension: number };
    clustering_input_sha256?: string;
    clustering_finding_ids?: string[];
    clustering?: MLDBSCANResult;
    cluster_config?: MLTriageClusterConfig;
    limitations: string[];
}
