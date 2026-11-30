import { matching, readCURL, readRecording, readRecordingEntryPage, readTreePage, recording } from "./schemas";
import { listDecoder } from "./validation";
import { assertCurrentAPIAccess, getAPIAccessRevision } from "./access";
import { readDeletedRecordings, readImportResult } from "./mutationSchemas";
import type {
    RecordingSession,
    RecordingEntryPageView,
    RecordingImportSession,
    AssignableRecordingKind,
    RecordingTreePageView,
    ImportResult,
    DeleteByPrefixResponse,
    CURLExport,
} from "@/types/api";
import { MAX_IMPORT_BYTES, validateImportOptions } from "@/utils/imports";
import { downloadBlob } from "@/utils/download";
import {
    resourceID,
    get,
    post,
    patch,
    del,
    delWithParams,
    ApiClientError,
    parseApiErrorResponse,
    buildQueryString,
    API_BASE,
    apiFetch,
} from "./client";

// Origin fields are optional so legacy host-only searches keep their meaning.
export type RecordingFilter = { scheme?: string; host?: string; port?: number; path_prefix?: string };
export type RecordingListParams = RecordingFilter & {
    limit?: number;
    offset?: number;
};
export async function listRecordings(params?: RecordingListParams, signal?: AbortSignal): Promise<RecordingSession[]> {
    const result = await get<RecordingSession[]>(
        `${API_BASE}/recordings`,
        params,
        signal,
        listDecoder<RecordingSession>("recording list", recording),
    );
    return result ?? [];
}

export function getRecording(
    id: string,
    includeEntries = false,
    maxBodyBytes = 0,
    signal?: AbortSignal,
): Promise<RecordingSession> {
    return get<RecordingSession>(
        `${API_BASE}/recordings/${resourceID(id)}`,
        {
            include_entries: includeEntries ? "true" : "false",
            max_body_bytes: maxBodyBytes || undefined,
        },
        signal,
        matching(readRecording, "id", id),
    );
}

export const RECORDING_ENTRY_PAGE_SIZE = 20;
export const RECORDING_PREVIEW_BODY_BYTES = 65_536;
export interface RecordingEntryPageParams {
    limit?: number;
    offset?: number;
    max_body_bytes?: number;
}

// Reject mismatched identities, bounds and cursors before a page enters the cache.
export async function getRecordingEntries(
    id: string,
    params: RecordingEntryPageParams = {},
    signal?: AbortSignal,
): Promise<RecordingEntryPageView> {
    const limit = params.limit ?? RECORDING_ENTRY_PAGE_SIZE;
    const offset = params.offset ?? 0;
    const maxBodyBytes = params.max_body_bytes ?? RECORDING_PREVIEW_BODY_BYTES;
    if (
        !Number.isSafeInteger(limit) ||
        limit < 1 ||
        limit > 50 ||
        !Number.isSafeInteger(offset) ||
        offset < 0 ||
        offset > 1_000_000 ||
        !Number.isSafeInteger(maxBodyBytes) ||
        maxBodyBytes < 1 ||
        maxBodyBytes > RECORDING_PREVIEW_BODY_BYTES
    ) {
        throw new Error("Choose a recording entry page within the supported limits.");
    }
    const page = readRecordingEntryPage(
        await get(
            `${API_BASE}/recordings/${resourceID(id)}/entries`,
            { limit, offset, max_body_bytes: maxBodyBytes },
            signal,
        ),
    );
    if (
        page.recording_id !== id ||
        page.offset !== offset ||
        page.max_body_bytes !== maxBodyBytes ||
        page.items.length > limit ||
        (page.next_offset !== undefined &&
            (page.items.length !== limit || page.next_offset !== offset + limit || page.next_offset > 1_000_000))
    ) {
        throw new Error("The server returned an invalid recording entry page identity, bounds or cursor.");
    }
    return page;
}

export function importRecordings(sessions: RecordingImportSession[]): Promise<ImportResult> {
    if (new TextEncoder().encode(JSON.stringify({ sessions })).length > MAX_IMPORT_BYTES) {
        return Promise.reject(new Error("The recordings payload exceeds the 10 MiB upload limit."));
    }
    return post(`${API_BASE}/recordings/import`, { sessions }, readImportResult);
}

// A purpose edit changes metadata while preserving the saved request sequence.
export function setRecordingKind(id: string, kind: AssignableRecordingKind): Promise<RecordingSession> {
    if (kind !== "independent" && kind !== "scenario")
        return Promise.reject(new Error("Choose independent examples or a scenario."));
    return patch(`${API_BASE}/recordings/${resourceID(id)}/kind`, { kind }, (value) => {
        const updated = matching(readRecording, "id", id)(value);
        if (updated.kind !== kind)
            throw new Error("The returned recording purpose does not match the selected choice.");
        return updated;
    });
}

async function importMultipart(path: string, file: File, fields?: Record<string, string>): Promise<ImportResult> {
    if (file.size === 0 || file.size > MAX_IMPORT_BYTES) {
        throw new Error("Select a nonempty file within the 10 MiB upload limit.");
    }
    const form = new FormData();
    form.append("file", file);
    for (const [name, value] of Object.entries(fields ?? {})) {
        if (value.trim()) form.append(name, value);
    }
    const res = await apiFetch(`${API_BASE}${path}`, { method: "POST", body: form });
    if (!res.ok) {
        throw new ApiClientError(res.status, await parseApiErrorResponse(res, "IMPORT_FAILED"));
    }
    return readImportResult(await res.json());
}

export function importHAR(file: File, excludePatterns = ""): Promise<ImportResult> {
    const error = validateImportOptions("har", excludePatterns, "");
    if (error) return Promise.reject(new Error(error));
    const patterns = excludePatterns
        .split(/[\r\n,]/)
        .map((pattern) => pattern.trim())
        .filter(Boolean)
        .join("\n");
    return importMultipart("/recordings/import/har", file, { exclude_patterns: patterns });
}

export function importOpenAPI(file: File, baseURL = ""): Promise<ImportResult> {
    const error = validateImportOptions("openapi", "", baseURL);
    if (error) return Promise.reject(new Error(error));
    return importMultipart("/recordings/import/openapi", file, { base_url: baseURL.trim() });
}

export function deleteRecording(id: string): Promise<void> {
    return del(`${API_BASE}/recordings/${resourceID(id)}`);
}

// Select by the original exchange index, even when a preview omits body bytes.
export function getRecordingCURL(id: string, exchangeIndex: number, signal?: AbortSignal): Promise<CURLExport> {
    return get<CURLExport>(
        `${API_BASE}/recordings/${resourceID(id)}/curl`,
        { exchange_index: exchangeIndex },
        signal,
        readCURL,
    );
}

// The cursor counts endpoint groups, rather than origins or visible tree nodes.
export async function getRecordingsTreePage(
    offset = 0,
    signal?: AbortSignal,
    limit = 50,
): Promise<RecordingTreePageView> {
    const page = readTreePage(await get(`${API_BASE}/recordings/tree/page`, { limit, offset }, signal));
    if (
        page.next_offset !== undefined &&
        (page.next_offset !== offset + limit || page.next_offset > 1_000_000 || !page.items.length)
    ) {
        throw new Error("The server returned an invalid recording tree page cursor.");
    }
    return page;
}

export function deleteRecordingsByPrefix(params: {
    scheme: string;
    host: string;
    port: number;
    path_prefix?: string;
}): Promise<DeleteByPrefixResponse> {
    return delWithParams<DeleteByPrefixResponse>(`${API_BASE}/recordings/by-prefix`, params, readDeletedRecordings);
}

export async function exportRecordings(params?: RecordingFilter, signal?: AbortSignal): Promise<void> {
    const url = `${API_BASE}/recordings/export${buildQueryString(params)}`;
    const startedAt = getAPIAccessRevision();

    const res = await apiFetch(url, { signal });
    if (!res.ok) {
        throw new ApiClientError(res.status, await parseApiErrorResponse(res, "EXPORT_FAILED"));
    }
    const blob = await res.blob();
    signal?.throwIfAborted();
    assertCurrentAPIAccess(startedAt);
    downloadBlob(blob, "recordings-export.json");
}
