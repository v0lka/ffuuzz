import type { AnalysisJob, AnalysisJobItem } from "@/types/analysisJobs";

// Contract fixtures describe saved receipts without contacting a model provider.
export const jobFixture: AnalysisJob = {
    job_id: "job-1", campaign_id: "campaign-1", status: "running", mode: "missing", model_requested: "fixture/model",
    created_at: "2026-10-17T12:00:00Z", updated_at: "2026-10-17T12:00:01Z", deadline_at: "2026-10-17T13:00:00Z", cancel_requested: false,
    total: 5, queued: 2, running: 1, succeeded: 1, failed: 1, skipped: 0, cancelled: 0, interrupted: 0,
};
export const jobItemFixture: AnalysisJobItem = { job_id: "job-1", ordinal: 1, finding_id: "finding-1", analysis_id: "attempt-1", status: "failed", error_code: "PROVIDER_TIMEOUT", outcome_unknown: true, updated_at: "2026-10-17T12:00:01Z" };
