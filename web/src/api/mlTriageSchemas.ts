import type { AdditionalFeatureName } from "@/types/features";
import { additionalFeatureNames } from "@/types/features";
import type { MLTriageModelRecord, MLTriageRun, MLTriageRunItem } from "@/types/mlTriage";
import {
    array,
    boolean,
    decoder,
    fields,
    finite,
    integer,
    isObject,
    nonempty,
    nullable,
    object,
    oneOf,
    optional,
    text,
    timestamp,
} from "./validation";

// Shape validation complements the existing accounting and bounded-value checks.
const classification = object({
    ...fields("examples groups true_positive false_positive true_negative false_negative", integer),
    ...fields("accuracy balanced_accuracy recall f1 auroc average_precision brier", finite),
    precision: optional(finite),
});
const ranking = object({
    ...fields("examples groups comparable_pairs", integer),
    ...fields("ndcg_at_10 pairwise_accuracy baseline_ndcg_at_10 baseline_pairwise_accuracy", finite),
});
const split = object(
    fields(
        "examples groups true_positive false_positive true_positive_groups false_positive_groups priority_examples priority_groups priority_levels",
        integer,
    ),
);
const featureCounts = (value: unknown): value is Record<AdditionalFeatureName, number> =>
    isObject(value) && additionalFeatureNames.every((name) => integer(value[name]));
const coverage = object({ legacy_examples: integer, current_examples: integer, present: featureCounts });
const summary = object({
    schema_version: integer,
    feature_schema_version: integer,
    ...fields("algorithm_version state label_source dataset_sha256 model_digest", text),
    advisory: oneOf(true),
    config: object(fields("seed trees max_depth rank_iterations", integer)),
    samples: object({
        input_examples: integer,
        duplicates_removed: integer,
        train: split,
        validation: split,
        test: split,
    }),
    classifier: object({
        state: text,
        reason_code: optional(text),
        algorithm_version: text,
        train_samples: integer,
        ...fields("validation test validation_baseline test_baseline", optional(classification)),
    }),
    ranker: object({
        state: text,
        reason_code: optional(text),
        algorithm_version: text,
        train_samples: integer,
        train_pairs: integer,
        ...fields("validation test", optional(ranking)),
    }),
    limitations: array(text),
    feature_coverage: optional(object({ train: coverage, validation: coverage, test: coverage })),
});
export const readMLTriageModel = decoder<MLTriageModelRecord>(
    "ML triage model",
    object({
        model_id: nonempty,
        campaign_id: nonempty,
        created_at: timestamp,
        model_digest: text,
        training_campaign_ids: array(text),
        summary,
    }),
);
const clustering = object({
    schema_version: integer,
    algorithm_version: text,
    state: text,
    reason_code: optional(text),
    epsilon: finite,
    min_samples: integer,
    dimension: integer,
    assignments: nullable(array(finite)),
    core: nullable(array(boolean)),
    sizes: nullable(array(integer)),
    clusters: integer,
    noise: integer,
});
export const readMLTriageRun = decoder<MLTriageRun>(
    "ML triage run",
    object({
        ...fields("run_id campaign_id model_id model_digest input_sha256 clustering_state status", nonempty),
        created_at: timestamp,
        advisory: oneOf(true),
        ...fields("selected scored excluded", integer),
        clustering_reason: optional(text),
        clustering_identity: optional(object({ model: text, model_digest: text, dimension: integer })),
        clustering_input_sha256: optional(text),
        clustering_finding_ids: optional(array(text)),
        clustering: optional(clustering),
        cluster_config: optional(object({ epsilon: finite, min_samples: integer })),
        limitations: array(text),
    }),
);
const prediction = object({
    schema_version: integer,
    feature_schema_version: integer,
    advisory: oneOf(true),
    model_digest: text,
    input_sha256: text,
    classifier: object({
        state: text,
        reason_code: optional(text),
        false_positive_score: optional(finite),
        predicted_label: optional(text),
    }),
    ranker: object({ state: text, reason_code: optional(text), priority_score: optional(finite) }),
    limitations: array(text),
});
export const readMLTriageItems = decoder<MLTriageRunItem[]>(
    "ML triage items",
    array(
        object({
            finding_id: nonempty,
            input_sha256: optional(text),
            state: text,
            reason_code: optional(text),
            prediction: optional(prediction),
            cluster_id: optional(finite),
            cluster_core: optional(boolean),
            cluster_state: text,
            cluster_reason: optional(text),
            training_member: boolean,
            rank: optional(integer),
        }),
    ),
);
