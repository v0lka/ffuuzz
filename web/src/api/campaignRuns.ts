import { API_BASE, ApiClientError, apiFetch, get, parseApiErrorResponse } from "./client";
import { isCampaignRun, type CampaignRun } from "@/types/control-api.generated";

export const CAMPAIGN_RUN_PAGE_SIZE = 20;
export const MAX_CAMPAIGN_RUN_OFFSET = 1_000_000;

// Signed decimal comparisons preserve both int64 limits without number conversion.
function validSeed(seed: string): boolean {
    const negative = seed.startsWith("-");
    const magnitude = negative ? seed.slice(1) : seed;
    const limit = negative ? "9223372036854775808" : "9223372036854775807";
    return magnitude.length < limit.length || (magnitude.length === limit.length && magnitude <= limit);
}

// Each receipt belongs to one main run; seeds remain exact decimal strings.
export function readCampaignRun(value: unknown, campaignId: string, id?: string): CampaignRun {
    if (!isCampaignRun(value)) throw new Error("The server returned an invalid campaign run.");
    const counters = [
        value.tests_done,
        value.findings_total,
        value.observed_findings,
        value.execution.requests_sent,
        value.execution.request_errors,
        value.execution.tasks_generated,
        value.execution.tasks_completed,
        value.execution.corpus.sessions,
        value.execution.corpus.exchanges,
    ];
    if (
        !value.id ||
        value.campaign_id !== campaignId ||
        (id !== undefined && value.id !== id) ||
        counters.some((count) => count < 0) ||
        value.config_version < 1 ||
        !value.algorithm_version ||
        value.algorithm_version.length > 128 ||
        !validSeed(value.seed) ||
        (value.corpus_sha256 !== undefined && !/^[a-f\d]{64}$/i.test(value.corpus_sha256))
    )
        throw new Error("The campaign run does not match the selected identity or contains invalid measurements.");
    if (
        value.source_run_id !== undefined &&
        !/^[a-f\d]{8}-[a-f\d]{4}-[a-f\d]{4}-[a-f\d]{4}-[a-f\d]{12}$/i.test(value.source_run_id)
    )
        throw new Error("The campaign run contains an invalid source identity.");
    const {
        campaign_id,
        status,
        created_at,
        started_at,
        finished_at,
        seed,
        config_version,
        algorithm_version,
        corpus_sha256,
        recording_ids,
        tests_done,
        findings_total,
        observed_findings,
        execution,
        completion_reason,
    } = value;
    return {
        id: value.id,
        campaign_id,
        status,
        created_at,
        seed,
        config_version,
        algorithm_version,
        recording_ids: recording_ids ? [...recording_ids] : null,
        tests_done,
        findings_total,
        observed_findings,
        execution,
        inputs_retained: value.inputs_retained,
        ...(value.source_run_id !== undefined ? { source_run_id: value.source_run_id } : {}),
        ...(value.inputs_expire_at !== undefined ? { inputs_expire_at: value.inputs_expire_at } : {}),
        ...(started_at !== undefined ? { started_at } : {}),
        ...(finished_at !== undefined ? { finished_at } : {}),
        ...(corpus_sha256 !== undefined ? { corpus_sha256 } : {}),
        ...(completion_reason !== undefined ? { completion_reason } : {}),
    };
}

// Reads use bounded pages and normal access/cancellation handling without run commands.
export async function listCampaignRuns(campaignId: string, offset = 0, signal?: AbortSignal): Promise<CampaignRun[]> {
    const rows = await get(
        `${API_BASE}/campaigns/${encodeURIComponent(campaignId)}/runs`,
        { limit: CAMPAIGN_RUN_PAGE_SIZE, offset },
        signal,
    );
    if (!Array.isArray(rows) || rows.length > CAMPAIGN_RUN_PAGE_SIZE)
        throw new Error("The server returned an invalid campaign run history page.");
    const runs = rows.map((row) => readCampaignRun(row, campaignId));
    if (new Set(runs.map((run) => run.id)).size !== runs.length)
        throw new Error("The campaign run history contains duplicate identities.");
    return runs;
}
export async function getCampaignRun(campaignId: string, id: string, signal?: AbortSignal): Promise<CampaignRun> {
    return readCampaignRun(
        await get(
            `${API_BASE}/campaigns/${encodeURIComponent(campaignId)}/runs/${encodeURIComponent(id)}`,
            undefined,
            signal,
        ),
        campaignId,
        id,
    );
}

// Deletion removes only the sensitive snapshot, and requires the documented acknowledgement.
export async function deleteCampaignRunInputs(campaignId: string, id: string): Promise<void> {
    const response = await apiFetch(
        `${API_BASE}/campaigns/${encodeURIComponent(campaignId)}/runs/${encodeURIComponent(id)}/inputs`,
        { method: "DELETE" },
    );
    if (!response.ok) throw new ApiClientError(response.status, await parseApiErrorResponse(response));
    if (response.status !== 204) throw new Error("The server did not confirm input deletion.");
}
