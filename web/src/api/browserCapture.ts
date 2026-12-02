import { isUUID } from "@/utils/id";
import { API_BASE, apiFetch, get, ApiClientError, parseApiErrorResponse } from "./client";
import { operationRead } from "./operationTransport";
import {
    arrayOrEmpty,
    boolean,
    decoder,
    integer,
    nullable,
    object,
    oneOf,
    optional,
    refine,
    text,
    timestamp,
} from "./validation";
import {
    browserCaptureStates,
    type BrowserAvailability,
    type BrowserCaptureConfig,
    type BrowserCapturePage,
    type BrowserCaptureRecordingsPage,
    type BrowserCaptureSession,
} from "@/types/browserCapture";

const root = `${API_BASE}/browser-capture`;
const uuid = refine(text, isUUID);
const session = object({
    id: uuid,
    target_url: text,
    allowed_origins: arrayOrEmpty(text),
    status: oneOf(...browserCaptureStates),
    created_at: timestamp,
    updated_at: timestamp,
    started_at: optional(timestamp),
    completed_at: optional(timestamp),
    partial: boolean,
    reason: optional(text),
    last_blocked_reason: optional(text),
    last_blocked_origin: optional(text),
    process_exited: boolean,
    profile_removed: boolean,
    finalization_pending: boolean,
    stats: object({
        requests: integer,
        attempted: integer,
        saved: integer,
        failed: integer,
        blocked: integer,
        truncated: integer,
        in_flight: integer,
    }),
});
const recording = object({
    id: uuid,
    recording_id: nullable(uuid),
    created_at: timestamp,
    method: optional(text),
    origin: optional(text),
    path: optional(text),
    response_status: optional(integer),
    body_truncated: boolean,
});
const readSession = decoder<BrowserCaptureSession>("browser capture session", session);
const readAvailability = decoder<BrowserAvailability>(
    "browser availability",
    refine(
        object({ available: boolean, code: text, version: optional(text) }),
        (value) => value.available === (value.code === "AVAILABLE"),
    ),
);
const readSessions = decoder<BrowserCapturePage<BrowserCaptureSession>>(
    "browser capture history",
    object({ items: arrayOrEmpty(session), limit: integer, offset: integer, has_more: boolean }),
);
const readRecordings = decoder<BrowserCaptureRecordingsPage>(
    "browser capture recordings",
    object({ items: arrayOrEmpty(recording), limit: integer, offset: integer, has_more: boolean }),
);
const identified = (id: string) => (value: unknown) => {
    const result = readSession(value);
    if (result.id.toLowerCase() !== id.toLowerCase())
        throw new Error("The server returned a different browser capture session.");
    return result;
};
function bounded<T>(page: BrowserCapturePage<T>, limit: number, offset: number) {
    if (
        page.limit !== limit ||
        page.offset !== offset ||
        page.items.length > limit ||
        offset > 1_000_000 ||
        limit < 1 ||
        limit > 50
    )
        throw new Error("The server returned an invalid browser capture page.");
    return page;
}
export const getBrowserAvailability = (signal?: AbortSignal) =>
    operationRead(async (signal) => readAvailability(await get(`${root}/availability`, undefined, signal)), signal);
export const getBrowserCapture = (id: string, signal?: AbortSignal) =>
    operationRead(
        async (signal) => identified(id)(await get(`${root}/sessions/${encodeURIComponent(id)}`, undefined, signal)),
        signal,
    );
export const getBrowserCaptures = (offset: number, limit: number, signal?: AbortSignal) =>
    operationRead(
        async (signal) =>
            bounded(readSessions(await get(`${root}/sessions`, { limit, offset }, signal)), limit, offset),
        signal,
    );
export const getBrowserCaptureRecordings = (id: string, offset: number, limit: number, signal?: AbortSignal) =>
    operationRead(
        async (signal) =>
            bounded(
                readRecordings(
                    await get(`${root}/sessions/${encodeURIComponent(id)}/recordings`, { limit, offset }, signal),
                ),
                limit,
                offset,
            ),
        signal,
    );

// A bounded lost acknowledgement is unknown, never an invitation to create another ID.
async function command(path: string, id: string, config?: BrowserCaptureConfig): Promise<BrowserCaptureSession> {
    return operationRead(async (signal) => {
        const response = await apiFetch(path, {
            method: "POST",
            signal,
            ...(config ? { headers: { "Content-Type": "application/json" }, body: JSON.stringify(config) } : {}),
        });
        if (!response.ok) throw new ApiClientError(response.status, await parseApiErrorResponse(response));
        if (response.status !== 202) throw new Error("The browser command acknowledgement was not accepted.");
        return identified(id)(await response.json());
    });
}
export const startBrowserCapture = (config: BrowserCaptureConfig) => command(`${root}/sessions`, config.id, config);
export const stopBrowserCapture = (id: string) => command(`${root}/sessions/${encodeURIComponent(id)}/stop`, id);
