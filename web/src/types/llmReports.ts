import type * as ControlAPI from "./control-api.generated";

// Report advice has its own durable lifecycle, separate from formal findings.
export const llmReportLabels = {
    queued: "Queued",
    running: "Running",
    succeeded: "Succeeded",
    failed: "Failed",
    cancelled: "Cancelled",
    interrupted: "Interrupted",
} as const;
export type LLMReportStatus = keyof typeof llmReportLabels;
export interface LLMReportInput {
    finding_ids?: string[];
}
export type AdvisoryReportView = Omit<ControlAPI.LLMReport, "status" | "advisory"> & {
    status: LLMReportStatus;
    advisory: true;
};
export type LLMReport = AdvisoryReportView;
export const isActiveLLMReport = (report: LLMReport) => report.status === "queued" || report.status === "running";
