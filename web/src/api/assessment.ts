import { attempt, dataset, readAttempt, readFeatures, readReview, review } from "./assessmentSchemas";
import { matching } from "./schemas";
import { array, decoder, isObject, type Check } from "./validation";
import { API_BASE, ApiClientError, apiFetch, get, parseApiErrorResponse, post } from "./client";
import type {
    DatasetExample,
    FindingAnalysisAttempt,
    FindingAnalysisInput,
    FindingFeatures,
    FindingReview,
    ReviewInput,
} from "@/types/assessment";
import { topLevelJSONValue } from "@/utils/jsonSource";

// Empty history pages use HTTP 204; malformed responses stay visible as read errors.
async function page<T>(
    path: string,
    limit: number,
    offset: number,
    check: Check<T>,
    signal?: AbortSignal,
): Promise<T[]> {
    const result = await get<T[]>(path, { limit, offset }, signal, (value) =>
        decoder<T[]>("history page", array(check))(value === undefined ? [] : value),
    );
    if (result === undefined) return [];
    if (!Array.isArray(result)) throw new Error("The server returned an invalid history page. Refresh to retry.");
    return result;
}
export const getFindingFeatures = (id: string, signal?: AbortSignal) =>
    get<FindingFeatures>(`${API_BASE}/findings/${encodeURIComponent(id)}/features`, undefined, signal, readFeatures);
export const listFindingReviews = (id: string, offset = 0, signal?: AbortSignal) =>
    page<FindingReview>(`${API_BASE}/findings/${encodeURIComponent(id)}/reviews`, 20, offset, review, signal);
export const createFindingReview = (id: string, input: ReviewInput) =>
    post(`${API_BASE}/findings/${encodeURIComponent(id)}/reviews`, input, matching(readReview, "finding_id", id));
export const listFindingAnalyses = (id: string, offset = 0, signal?: AbortSignal) =>
    page<FindingAnalysisAttempt>(
        `${API_BASE}/findings/${encodeURIComponent(id)}/analyses`,
        20,
        offset,
        attempt,
        signal,
    );
export const getCampaignDataset = (id: string, offset = 0, signal?: AbortSignal) =>
    page<DatasetExample>(`${API_BASE}/campaigns/${encodeURIComponent(id)}/dataset`, 50, offset, dataset, signal);

// Exact-attempt links read the existing detail endpoint, retaining only receipt fields.
export async function getFindingAnalysisAttempt(
    findingId: string,
    analysisId: string,
    signal?: AbortSignal,
): Promise<FindingAnalysisAttempt> {
    const row = await get<FindingAnalysisAttempt>(
        `${API_BASE}/findings/${encodeURIComponent(findingId)}/analyses/${encodeURIComponent(analysisId)}`,
        undefined,
        signal,
        readAttempt,
    );
    if (
        !row ||
        row.id !== analysisId ||
        row.finding_id !== findingId ||
        !["running", "succeeded", "failed", "interrupted"].includes(row.status)
    )
        throw new Error("The saved analysis receipt does not match the selected attempt.");
    const {
        id,
        finding_id,
        status,
        started_at,
        completed_at,
        evidence_schema_version,
        input_sha256,
        prompt_version,
        model_requested,
        model_used,
        error_code,
        analysis,
    } = row;
    return {
        id,
        finding_id,
        status,
        started_at,
        completed_at,
        evidence_schema_version,
        input_sha256,
        prompt_version,
        model_requested,
        model_used,
        error_code,
        analysis,
    };
}

export async function getFindingAnalysisInput(
    findingId: string,
    attempt: FindingAnalysisAttempt,
    signal?: AbortSignal,
): Promise<FindingAnalysisInput> {
    const response = await apiFetch(
        `${API_BASE}/findings/${encodeURIComponent(findingId)}/analyses/${encodeURIComponent(attempt.id)}`,
        { method: "GET", signal },
    );
    if (!response.ok) throw new ApiClientError(response.status, await parseApiErrorResponse(response));
    const source = await response.text();
    const detail: unknown = JSON.parse(source);
    if (!isObject(detail)) throw new Error("The server returned an invalid analysis input response.");
    if (
        detail.id !== attempt.id ||
        detail.finding_id !== findingId ||
        detail.input_sha256 !== attempt.input_sha256 ||
        detail.evidence_schema_version !== attempt.evidence_schema_version
    )
        throw new Error(
            "The returned analysis input does not match this attempt's provenance. Reload history before retrying.",
        );
    if (
        !detail.evidence_schema_version ||
        typeof detail.input_sha256 !== "string" ||
        !/^[a-f0-9]{64}$/i.test(detail.input_sha256) ||
        !isObject(detail.input)
    )
        throw new Error("No reproducible input snapshot is recorded for this attempt.");
    if (detail.input.finding_id !== findingId || detail.input.schema_version !== detail.evidence_schema_version)
        throw new Error("The saved input belongs to different evidence. Reload history before retrying.");
    // Shared structural scanning retains exact snapshot bytes, escapes and numbers.
    const json = topLevelJSONValue(source, "input");
    if (json === undefined) throw new Error("The saved analysis input is unavailable.");
    if (new TextEncoder().encode(json).length > 128 * 1024)
        throw new Error("The saved analysis input exceeds the supported 128 KiB limit.");
    return { input: detail.input, json };
}
