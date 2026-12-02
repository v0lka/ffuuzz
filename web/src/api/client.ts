import { decoder, isObject } from "./validation";
import { isAPIError } from "@/types/control-api.generated";
import type { APIError } from "@/types/api";
import { getAPIAccessRevision, getAPIToken, requireAPIToken } from "./access";

export const API_BASE = "/api/v1";

// IDs occupy one path segment; dot segments would be normalized before the request.
export function resourceID(value: string): string {
    if (!value || value === "." || value === "..") throw new Error("Invalid resource ID.");
    return encodeURIComponent(value);
}

// All API requests, including uploads, downloads and streams, share access headers.
export async function apiFetch(url: string, init: RequestInit = {}): Promise<Response> {
    const token = getAPIToken();
    const revision = getAPIAccessRevision();
    const headers = new Headers(init.headers);
    if (token) headers.set("Authorization", `Bearer ${token}`);
    const response = await fetch(url, { ...init, headers: Object.fromEntries(headers) });
    if (response.status === 401 && revision === getAPIAccessRevision()) requireAPIToken();
    return response;
}

class ApiClientError extends Error {
    public status: number;
    public code: string;
    public requestId: string;
    public fields?: APIError["fields"];

    constructor(status: number, body: APIError) {
        super(body.message);
        this.name = "ApiClientError";
        this.status = status;
        this.code = body.error;
        this.requestId = body.request_id;
        this.fields = body.fields;
    }
}

async function parseApiErrorResponse(res: Response, defaultError = "UNKNOWN"): Promise<APIError> {
    try {
        return decoder<APIError>("API error", isAPIError)(await res.json());
    } catch (error) {
        // Cancellation while reading an error body remains cancellation.
        if (isObject(error) && error.name === "AbortError") throw error;
        return { error: defaultError, message: res.statusText, request_id: "" };
    }
}

function buildQueryString(params?: Record<string, string | number | undefined>): string {
    if (!params) return "";
    const sp = new URLSearchParams();
    for (const [key, value] of Object.entries(params)) {
        if (value !== undefined && value !== "") {
            sp.set(key, String(value));
        }
    }
    const qs = sp.toString();
    return qs ? `?${qs}` : "";
}

async function request(
    method: string,
    url: string,
    body?: unknown,
    signal?: AbortSignal,
    decode?: (value: unknown) => unknown,
): Promise<unknown> {
    const headers: Record<string, string> = {};
    if (body !== undefined) {
        headers["Content-Type"] = "application/json";
    }

    const res = await apiFetch(url, {
        method,
        headers,
        ...(signal ? { signal } : {}),
        body: body !== undefined ? JSON.stringify(body) : undefined,
    });

    if (res.status === 204) {
        // Decoders decide whether an empty response is valid for this endpoint.
        return decode ? decode(undefined) : undefined;
    }

    if (!res.ok) {
        throw new ApiClientError(res.status, await parseApiErrorResponse(res));
    }

    const value: unknown = await res.json();
    return decode ? decode(value) : value;
}

// Typed JSON results require a decoder; unvalidated callers receive unknown.
export function get<T>(
    url: string,
    params: Record<string, string | number | undefined> | undefined,
    signal: AbortSignal | undefined,
    decode: (value: unknown) => T,
): Promise<T>;
export function get(
    url: string,
    params?: Record<string, string | number | undefined>,
    signal?: AbortSignal,
): Promise<unknown>;
export function get(
    url: string,
    params?: Record<string, string | number | undefined>,
    signal?: AbortSignal,
    decode?: (value: unknown) => unknown,
): Promise<unknown> {
    return request("GET", `${url}${buildQueryString(params)}`, undefined, signal, decode);
}

export function post<T>(url: string, body: unknown, decode: (value: unknown) => T, signal?: AbortSignal): Promise<T>;
export function post(url: string, body?: unknown): Promise<unknown>;
export function post(
    url: string,
    body?: unknown,
    decode?: (value: unknown) => unknown,
    signal?: AbortSignal,
): Promise<unknown> {
    return request("POST", url, body, signal, decode);
}

export async function del(url: string): Promise<void> {
    await request("DELETE", url);
}

export function put<T>(url: string, body: unknown, decode: (value: unknown) => T): Promise<T>;
export function put(url: string, body?: unknown): Promise<unknown>;
export function put(url: string, body?: unknown, decode?: (value: unknown) => unknown): Promise<unknown> {
    return request("PUT", url, body, undefined, decode);
}

export function patch<T>(url: string, body: unknown, decode: (value: unknown) => T): Promise<T>;
export function patch(url: string, body?: unknown): Promise<unknown>;
export function patch(url: string, body?: unknown, decode?: (value: unknown) => unknown): Promise<unknown> {
    return request("PATCH", url, body, undefined, decode);
}

export function delWithParams<T>(
    url: string,
    params: Record<string, string | number | undefined> | undefined,
    decode: (value: unknown) => T,
): Promise<T>;
export function delWithParams(url: string, params?: Record<string, string | number | undefined>): Promise<unknown>;
export function delWithParams(
    url: string,
    params?: Record<string, string | number | undefined>,
    decode?: (value: unknown) => unknown,
): Promise<unknown> {
    return request("DELETE", `${url}${buildQueryString(params)}`, undefined, undefined, decode);
}

export { ApiClientError, parseApiErrorResponse, buildQueryString };
