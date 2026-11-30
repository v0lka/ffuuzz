import { API_BASE, ApiClientError, apiFetch, get, parseApiErrorResponse } from "./client";
import type { AnalysisJob, AnalysisJobInput, AnalysisJobItem } from "@/types/analysisJobs";
import { operationRead } from "./operationTransport";
import {
    array,
    boolean,
    decoder,
    fields,
    integer,
    nonempty,
    object,
    oneOf,
    optional,
    text,
    timestamp,
} from "./validation";

const readJobShape = decoder<AnalysisJob>(
    "analysis job",
    object({
        job_id: nonempty,
        campaign_id: nonempty,
        status: oneOf("queued", "running", "completed", "partial", "failed", "cancelled", "interrupted"),
        mode: oneOf("missing", "reanalyze"),
        retry_of: optional(text),
        model_requested: text,
        ...fields("created_at updated_at deadline_at", timestamp),
        finished_at: optional(timestamp),
        cancel_requested: boolean,
        ...fields("total queued running succeeded failed skipped cancelled interrupted", integer),
        error_code: optional(text),
    }),
);
const readItemCheck = object({
    job_id: nonempty,
    ordinal: integer,
    finding_id: nonempty,
    status: oneOf("queued", "running", "succeeded", "failed", "skipped", "cancelled", "interrupted"),
    analysis_id: optional(text),
    error_code: optional(text),
    outcome_unknown: boolean,
    updated_at: timestamp,
});
const readItemPage = decoder<AnalysisJobItem[]>("analysis item page", array(readItemCheck));

// Refuse malformed receipts rather than deriving a successful job from coverage.
function receipt(input: unknown): AnalysisJob {
    let value: AnalysisJob;
    try {
        value = readJobShape(input);
    } catch {
        throw new Error(
            "The server returned an invalid analysis job receipt. Refresh saved jobs before another submission.",
        );
    }
    const counters = [
        "total",
        "queued",
        "running",
        "succeeded",
        "failed",
        "skipped",
        "cancelled",
        "interrupted",
    ] as const;
    // The decoder owns structure; the receipt still enforces accounting semantics.
    if (value.total > 10_000 || counters.slice(1).reduce((sum, key) => sum + value[key], 0) !== value.total)
        throw new Error(
            "The server returned an invalid analysis job receipt. Refresh saved jobs before another submission.",
        );
    return value;
}
async function writeJob(path: string, key?: string, input?: AnalysisJobInput): Promise<AnalysisJob> {
    const headers: Record<string, string> = {};
    if (key) headers["Idempotency-Key"] = key;
    if (input) headers["Content-Type"] = "application/json";
    return operationRead(async (signal) => {
        const response = await apiFetch(`${API_BASE}${path}`, {
            method: "POST",
            headers,
            body: input ? JSON.stringify(input) : undefined,
            signal,
        });
        if (!response.ok) throw new ApiClientError(response.status, await parseApiErrorResponse(response));
        return receipt(await response.json());
    });
}
export const createAnalysisJob = async (campaignId: string, input: AnalysisJobInput, key: string) => {
    const job = await writeJob(`/campaigns/${encodeURIComponent(campaignId)}/analyze`, key, input);
    if (job.campaign_id !== campaignId) throw new Error("The accepted analysis job belongs to a different campaign.");
    return job;
};
export const cancelAnalysisJob = async (id: string) => {
    const job = await writeJob(`/analysis-jobs/${encodeURIComponent(id)}/cancel`);
    if (job.job_id !== id) throw new Error("The cancelled analysis job does not match the selected identity.");
    return job;
};
export const retryAnalysisJob = async (id: string, key: string) => {
    const job = await writeJob(`/analysis-jobs/${encodeURIComponent(id)}/retry`, key);
    if (job.retry_of !== undefined && job.retry_of !== id)
        throw new Error("The retried analysis job refers to a different original job.");
    return job;
};
export async function getAnalysisJob(id: string, signal?: AbortSignal) {
    const job = receipt(await get(`${API_BASE}/analysis-jobs/${encodeURIComponent(id)}`, undefined, signal));
    if (job.job_id !== id) throw new Error("The returned job does not match the selected identity.");
    return job;
}
export async function listAnalysisJobs(campaignId: string, offset = 0, signal?: AbortSignal): Promise<AnalysisJob[]> {
    const rows = await get(
        `${API_BASE}/campaigns/${encodeURIComponent(campaignId)}/analysis-jobs`,
        { limit: 20, offset },
        signal,
    );
    if (rows === undefined) return [];
    if (!Array.isArray(rows)) throw new Error("The server returned an invalid analysis job history page.");
    return rows.map((row) => {
        const job = receipt(row);
        if (job.campaign_id !== campaignId) throw new Error("The job history contains a different campaign.");
        return job;
    });
}
export async function listAnalysisJobItems(id: string, offset = 0, signal?: AbortSignal): Promise<AnalysisJobItem[]> {
    // Empty HTTP pages remain valid without accepting malformed JSON null.
    const rows = await get(
        `${API_BASE}/analysis-jobs/${encodeURIComponent(id)}/items`,
        { limit: 50, offset },
        signal,
        (value) => readItemPage(value === undefined ? [] : value),
    );
    // Structurally valid items must still belong to the requested job.
    if (rows.some((row) => row.job_id !== id))
        throw new Error("The server returned an invalid analysis job item page.");
    return rows;
}
