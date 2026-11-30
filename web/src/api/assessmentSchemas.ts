import type { DatasetExample, FindingAnalysisAttempt, FindingFeatures, FindingReview } from "@/types/assessment";
import { analysis } from "./schemas";
import {
    array,
    decoder,
    fields,
    integer,
    nonempty,
    nullable,
    object,
    oneOf,
    optional,
    record,
    text,
    timestamp,
} from "./validation";

// Features are versioned open maps; receipts, review labels and provenance are typed.
const digest = (value: unknown): value is string => typeof value === "string" && /^[a-f\d]{64}$/i.test(value);
const featureValues = record(
    (value): value is string | number | boolean | null =>
        value === null ||
        typeof value === "string" ||
        typeof value === "boolean" ||
        (typeof value === "number" && Number.isFinite(value)),
);
const priority = optional(oneOf(0, 1, 2, 3));
const features = object({
    schema_version: integer,
    input_sha256: digest,
    values: featureValues,
    missing: nullable(array(text)),
});
export const review = object({
    id: nonempty,
    finding_id: nonempty,
    revision: integer,
    label: oneOf("true_positive", "false_positive", "unknown"),
    priority,
    reviewer: text,
    reason: text,
    created_at: timestamp,
    ...fields("input_sha256 group_sha256", optional(digest)),
    features: optional(features),
});
export const attempt = object({
    id: nonempty,
    finding_id: nonempty,
    status: oneOf("running", "succeeded", "failed", "interrupted"),
    started_at: timestamp,
    completed_at: optional(timestamp),
    evidence_schema_version: integer,
    input_sha256: text,
    prompt_version: text,
    model_requested: text,
    ...fields("model_used error_code", optional(text)),
    analysis: optional(analysis),
});
export const dataset = object({
    ...fields("schema_version feature_schema_version review_revision", integer),
    finding_id: nonempty,
    label: oneOf("true_positive", "false_positive"),
    priority,
    split: oneOf("train", "validation", "test"),
    group_sha256: digest,
    input_sha256: digest,
    features: featureValues,
    missing: nullable(array(text)),
});
export const readFeatures = decoder<FindingFeatures>("finding features", features);
export const readAttempt = decoder<FindingAnalysisAttempt>("analysis attempt", attempt);
export const readReview = decoder<FindingReview>("finding review", review);
export const readDataset = decoder<DatasetExample>("dataset example", dataset);
