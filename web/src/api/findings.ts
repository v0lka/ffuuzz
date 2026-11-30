import { finding, matching, readArtifact, readCURL, readEvidence, readFinding, readFindingsExport } from "./schemas";
import { listDecoder } from "./validation";
import type {
    Finding,
    ArtifactPayload,
    LLMAnalysis,
    ReproduceResponse,
    FindingEvidence,
    CURLExport,
    FindingsExport,
    FindingsExportFilter,
    ReportFormat,
    FindingListParams,
} from "@/types/api";
import { resourceID, get, post, API_BASE, apiFetch, ApiClientError, parseApiErrorResponse } from "./client";
import { topLevelJSONValue } from "@/utils/jsonSource";
import { readAnalysis, readReproduce } from "./mutationSchemas";

export type { FindingListParams } from "@/types/api";

export async function listFindings(params?: FindingListParams, signal?: AbortSignal): Promise<Finding[]> {
    const result = await get<Finding[]>(
        `${API_BASE}/findings`,
        params,
        signal,
        listDecoder<Finding>("finding list", finding),
    );
    return result ?? [];
}

export function getFinding(id: string, signal?: AbortSignal): Promise<Finding> {
    return get<Finding>(`${API_BASE}/findings/${resourceID(id)}`, undefined, signal, matching(readFinding, "id", id));
}

// Legacy downloads retain numeric int64 tokens; preserve the root seed before parsing.
export async function getFindingArtifact(id: string, signal?: AbortSignal): Promise<ArtifactPayload | undefined> {
    const response = await apiFetch(`${API_BASE}/findings/${resourceID(id)}/artifact`, { method: "GET", signal });
    if (response.status === 204) return undefined;
    if (!response.ok) throw new ApiClientError(response.status, await parseApiErrorResponse(response));
    const source = await response.text(),
        seed = topLevelJSONValue(source, "mutation_seed");
    const artifact = readArtifact(JSON.parse(source));
    if (seed && /^-?(?:0|[1-9]\d*)$/.test(seed)) {
        const magnitude = seed.startsWith("-") ? seed.slice(1) : seed;
        const maxSafeInteger = "9007199254740991";
        if (
            magnitude.length > maxSafeInteger.length ||
            (magnitude.length === maxSafeInteger.length && magnitude > maxSafeInteger)
        )
            artifact.mutation_seed = seed;
    }
    return artifact;
}

// Fetching evidence never starts replay or an analyzer.
export function getFindingEvidence(id: string, signal?: AbortSignal): Promise<FindingEvidence> {
    return get<FindingEvidence>(
        `${API_BASE}/findings/${resourceID(id)}/evidence`,
        undefined,
        signal,
        matching(readEvidence, "finding_id", id),
    );
}

export function getFindingCURL(id: string, signal?: AbortSignal): Promise<CURLExport> {
    return get<CURLExport>(`${API_BASE}/findings/${resourceID(id)}/curl`, undefined, signal, readCURL);
}

export function exportFindings(
    format: Exclude<ReportFormat, "pdf">,
    filter: FindingsExportFilter,
    offset = 0,
    signal?: AbortSignal,
): Promise<FindingsExport> {
    return get<FindingsExport>(
        `${API_BASE}/findings/export`,
        { ...filter, format, limit: 50, offset },
        signal,
        readFindingsExport,
    );
}

export function reproduceFinding(id: string, runs = 3): Promise<ReproduceResponse> {
    return post(
        `${API_BASE}/findings/${resourceID(id)}/reproduce`,
        {
            runs,
        },
        matching(readReproduce, "finding_id", id),
    );
}

export function analyzeFinding(id: string): Promise<LLMAnalysis> {
    return post(`${API_BASE}/findings/${resourceID(id)}/analyze`, undefined, readAnalysis);
}
