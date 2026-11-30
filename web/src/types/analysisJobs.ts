import type * as ControlAPI from "./control-api.generated";

// Durable job outcomes are server receipts, independent of finding coverage.
export type AnalysisJobStatus = "queued" | "running" | "completed" | "partial" | "failed" | "cancelled" | "interrupted";
export type AnalysisItemStatus =
    | "queued"
    | "running"
    | "succeeded"
    | "failed"
    | "skipped"
    | "cancelled"
    | "interrupted";
export type AnalysisJobMode = "missing" | "reanalyze";
export interface AnalysisJobInput {
    mode: AnalysisJobMode;
    finding_ids?: string[];
}
export type AnalysisJobView = Omit<ControlAPI.AnalysisJob, "status" | "mode"> & {
    status: AnalysisJobStatus;
    mode: AnalysisJobMode;
};
export type AnalysisJob = AnalysisJobView;
export type AnalysisJobItemView = Omit<ControlAPI.AnalysisJobItem, "status"> & { status: AnalysisItemStatus };
export type AnalysisJobItem = AnalysisJobItemView;
export const isActiveAnalysisJob = (job: Pick<AnalysisJob, "status">) =>
    job.status === "queued" || job.status === "running";
export const analysisJobLabels: Record<AnalysisJobStatus, string> = {
    queued: "Queued",
    running: "Running",
    completed: "Completed",
    partial: "Partial",
    failed: "Failed",
    cancelled: "Cancelled",
    interrupted: "Interrupted",
};
