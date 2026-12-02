import type { LLMReport } from "@/types/llmReports";

// Fixed receipts exercise UI behavior without calling an external model.
export const reportCampaignId = "10000000-0000-4000-8000-000000000001";
export const reportId = "20000000-0000-4000-8000-000000000001";
export const findingReportId = "30000000-0000-4000-8000-000000000001";
export const llmReportFixture: LLMReport = {
    report_id: reportId, campaign_id: reportCampaignId, status: "succeeded", advisory: true, selected: 2,
    source_as_of: "2026-10-18T09:00:00Z", created_at: "2026-10-18T09:01:00Z", updated_at: "2026-10-18T09:01:30Z",
    deadline_at: "2026-10-18T09:03:00Z", finished_at: "2026-10-18T09:01:30Z", input_sha256: "a".repeat(64),
    prompt_version: "report-v1/" + "b".repeat(64), model_requested: "test-model", model_used: "test-model", outcome_unknown: false,
    content: "Review these observations against the verified evidence.",
};
