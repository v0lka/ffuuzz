import { API_BASE, apiFetch, ApiClientError, parseApiErrorResponse } from "./client";
import { operationRead } from "./operationTransport";
import { llmReportLabels, type LLMReport, type LLMReportInput } from "@/types/llmReports";
import {
    decoder,
    fields,
    integer,
    isObject,
    keyOf,
    nonempty,
    object,
    oneOf,
    optional,
    text as string,
    timestamp,
} from "./validation";

const readReport = decoder<LLMReport>(
    "LLM report receipt",
    object({
        report_id: nonempty,
        campaign_id: nonempty,
        status: keyOf(llmReportLabels),
        advisory: oneOf(true),
        selected: integer,
        ...fields("source_as_of created_at updated_at deadline_at", timestamp),
        finished_at: optional(timestamp),
        ...fields("input_sha256 prompt_version model_requested", string),
        ...fields("model_used error_code content", optional(string)),
        outcome_unknown: (value): value is boolean => typeof value === "boolean",
    }),
);

const invalid = () =>
    new Error(
        "The server returned an invalid LLM report receipt. Refresh saved reports before starting another request.",
    );
const text = (value: unknown): value is string => typeof value === "string" && value.length > 0 && value.length <= 4096;
const date = (value: unknown): value is string => text(value) && Number.isFinite(Date.parse(value));
const sameId = (a: string, b: string) => a.toLowerCase() === b.toLowerCase();

// Keep only public receipt fields; history never imports model content or input.
function receipt(value: unknown, campaignId: string, id?: string, history = false): LLMReport {
    if (!isObject(value)) throw invalid();
    const row = readReport(history ? { ...value, content: undefined } : value);
    if (
        !text(row.report_id) ||
        !text(row.campaign_id) ||
        !sameId(row.campaign_id, campaignId) ||
        (id && !sameId(row.report_id, id)) ||
        !Object.prototype.hasOwnProperty.call(llmReportLabels, row.status) ||
        row.advisory !== true ||
        !Number.isSafeInteger(row.selected) ||
        row.selected < 1 ||
        row.selected > 100 ||
        typeof row.outcome_unknown !== "boolean" ||
        ![row.source_as_of, row.created_at, row.updated_at, row.deadline_at].every(date) ||
        (row.finished_at !== undefined && !date(row.finished_at)) ||
        typeof row.input_sha256 !== "string" ||
        !/^[a-f\d]{64}$/i.test(row.input_sha256) ||
        !text(row.prompt_version) ||
        !text(row.model_requested) ||
        [row.model_used, row.error_code].some((v) => v !== undefined && !text(v))
    )
        throw invalid();
    if (
        !history &&
        row.content !== undefined &&
        (typeof row.content !== "string" || new TextEncoder().encode(row.content).length > 32 * 1024)
    )
        throw invalid();
    const {
        report_id,
        campaign_id,
        status,
        advisory,
        selected,
        source_as_of,
        created_at,
        updated_at,
        deadline_at,
        finished_at,
        input_sha256,
        prompt_version,
        model_requested,
        model_used,
        error_code,
        outcome_unknown,
    } = row;
    return {
        report_id,
        campaign_id,
        status,
        advisory,
        selected,
        source_as_of,
        created_at,
        updated_at,
        deadline_at,
        finished_at,
        input_sha256,
        prompt_version,
        model_requested,
        model_used,
        error_code,
        outcome_unknown,
        ...(!history && row.content !== undefined ? { content: row.content } : {}),
    };
}

// GET cancellation aborts a read only. Mutations never retry or cancel implicitly.
async function request(path: string, init: RequestInit = {}): Promise<unknown> {
    const response = await apiFetch(API_BASE + path, { ...init, cache: "no-store" });
    if (!response.ok) throw new ApiClientError(response.status, await parseApiErrorResponse(response));
    return response.status === 204 ? undefined : response.json();
}
export async function listLLMReports(campaignId: string, offset = 0, signal?: AbortSignal): Promise<LLMReport[]> {
    const rows = await request(`/campaigns/${encodeURIComponent(campaignId)}/llm-reports?limit=50&offset=${offset}`, {
        signal,
    });
    if (rows === undefined) return [];
    if (!Array.isArray(rows) || rows.length > 50) throw invalid();
    const reports = rows.map((row) => receipt(row, campaignId, undefined, true));
    if (new Set(reports.map((row) => row.report_id)).size !== reports.length) throw invalid();
    return reports;
}
export async function getLLMReport(campaignId: string, id: string, signal?: AbortSignal) {
    return receipt(await request(`/llm-reports/${encodeURIComponent(id)}`, { signal }), campaignId, id);
}
export async function createLLMReport(campaignId: string, input: LLMReportInput, key: string) {
    return operationRead(async (signal) =>
        receipt(
            await request(`/campaigns/${encodeURIComponent(campaignId)}/llm-reports`, {
                method: "POST",
                headers: { "Content-Type": "application/json", "Idempotency-Key": key },
                body: JSON.stringify(input),
                signal,
            }),
            campaignId,
        ),
    );
}
export async function cancelLLMReport(campaignId: string, id: string) {
    return operationRead(async (signal) =>
        receipt(
            await request(`/llm-reports/${encodeURIComponent(id)}/cancel`, { method: "POST", signal }),
            campaignId,
            id,
        ),
    );
}

// Network failures, invalid receipts and server errors can hide an accepted job.
export function hasUnknownReportOutcome(error: unknown) {
    return !(
        error instanceof ApiClientError &&
        ((error.status >= 400 && error.status < 500 && error.status !== 408 && error.status !== 499) ||
            error.code === "LLM_DISABLED")
    );
}
