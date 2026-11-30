import type { LLMAnalysis } from "./api";
import type * as Wire from "./control-api.generated";

// Human labels and prepared features never replace formal findings or model assessments.
export type ReviewLabel = "true_positive" | "false_positive" | "unknown";
export type ReviewPriority = 0 | 1 | 2 | 3;
// Generated fields own wire shape; UI labels, priorities and usable feature maps stay stricter.
export type FindingReview = Pick<
    Wire.FindingReview,
    "id" | "finding_id" | "revision" | "reviewer" | "reason" | "created_at" | "input_sha256" | "group_sha256"
> & { label: ReviewLabel; priority?: ReviewPriority; features?: FindingFeatures };
export type ReviewInput = Pick<Wire.ReviewInput, "reviewer" | "reason"> & {
    label: ReviewLabel;
    priority?: ReviewPriority;
    expected_revision: NonNullable<Wire.ReviewInput["expected_revision"]>;
};
export type FindingFeatures = Omit<Wire.FindingFeatures, "values"> & {
    values: NonNullable<Wire.FindingFeatures["values"]>;
};
export type DatasetExample = Omit<Wire.DatasetExample, "label" | "priority" | "split" | "features"> & {
    label: Exclude<ReviewLabel, "unknown">;
    priority?: ReviewPriority;
    split: "train" | "validation" | "test";
    features: NonNullable<Wire.DatasetExample["features"]>;
};
// Persisted analysis receipts omit private input/batch fields and retain historical UI analysis labels.
export type FindingAnalysisAttempt = Pick<
    Wire.AnalysisRun,
    | "id"
    | "finding_id"
    | "started_at"
    | "completed_at"
    | "evidence_schema_version"
    | "input_sha256"
    | "prompt_version"
    | "model_requested"
    | "model_used"
    | "error_code"
> & { status: "running" | "succeeded" | "failed" | "interrupted"; analysis?: LLMAnalysis };
export interface FindingAnalysisInput {
    input: Record<string, unknown>;
    json: string;
}
export const reviewLabels: Record<ReviewLabel, string> = {
    true_positive: "True positive",
    false_positive: "False positive",
    unknown: "Unknown",
};
// Priority is an explicit human review order, independent of formal severity.
export const reviewPriorityLabels: Record<ReviewPriority, string> = {
    0: "0 — Lowest",
    1: "1",
    2: "2",
    3: "3 — Highest",
};
export const humanPriorityLabel = (priority?: ReviewPriority) =>
    priority === undefined ? "Not labeled" : reviewPriorityLabels[priority];
