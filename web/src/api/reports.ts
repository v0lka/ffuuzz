import type { CampaignReportOptions } from "@/types/api";
import { API_BASE, apiFetch, ApiClientError, parseApiErrorResponse } from "./client";

// Reports are downloaded as inert files, including server-generated PDF bytes.
export async function getCampaignReport(
    id: string,
    options: CampaignReportOptions,
    protocol: "http" | "grpc" = "http",
    signal?: AbortSignal,
): Promise<Blob> {
    const response = await apiFetch(
        `${API_BASE}${protocol === "grpc" ? "/grpc" : ""}/campaigns/${encodeURIComponent(id)}/report`,
        {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify(options),
            signal,
        },
    );
    if (!response.ok) throw new ApiClientError(response.status, await parseApiErrorResponse(response, "REPORT_FAILED"));
    return response.blob();
}
