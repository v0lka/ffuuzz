import { API_BASE, ApiClientError, get, parseApiErrorResponse } from "./client";
import { isOperation, type Operation } from "@/types/control-api.generated";

export const operationIdentity = (value: string) =>
    value.length > 0 && value.length <= 128 && !/[\s\x00-\x1f\x7f]/.test(value);

// Persist only public receipt fields; each caller checks its own kind and identities.
export function readOperation(value: unknown, context: string, id?: string): Operation {
    if (
        !isOperation(value) ||
        !operationIdentity(value.id) ||
        (id !== undefined && value.id !== id) ||
        !["QUEUED", "RUNNING", "COMPLETED", "FAILED", "INTERRUPTED"].includes(value.status) ||
        (value.error_code !== undefined && !/^[A-Z][A-Z0-9_]{0,63}$/.test(value.error_code))
    )
        throw new Error(`The server returned an invalid ${context} receipt.`);
    const { id: receiptId, kind, status, created_at, updated_at } = value;
    return {
        id: receiptId,
        kind,
        status,
        created_at,
        updated_at,
        ...(value.resource_id !== undefined ? { resource_id: value.resource_id } : {}),
        ...(value.run_id !== undefined ? { run_id: value.run_id } : {}),
        ...(value.error_code !== undefined ? { error_code: value.error_code } : {}),
    };
}

// Acceptance parsing never resubmits a command or follows a returned URL.
export async function acceptedOperation(
    response: Response,
    read: (value: unknown) => Operation,
    context: string,
): Promise<Operation> {
    if (!response.ok) throw new ApiClientError(response.status, await parseApiErrorResponse(response));
    if (response.status !== 202)
        throw new Error(`The server returned an invalid ${context} acceptance acknowledgement.`);
    const receipt = read(await response.json());
    if (response.headers.get("Location") !== `${API_BASE}/operations/${encodeURIComponent(receipt.id)}`)
        throw new Error(`The server returned an invalid ${context} location.`);
    return receipt;
}

// Aborting or timing out a read never cancels accepted server work.
export async function operationRead<T>(read: (signal: AbortSignal) => Promise<T>, signal?: AbortSignal): Promise<T> {
    const controller = new AbortController(),
        abort = () => controller.abort();
    let detach!: () => void;
    // Waiting on another command must settle too, even when that promise owns its own signal.
    const cancelled = new Promise<never>((_resolve, reject) => {
        const rejectAbort = () => reject(new DOMException("Operation observation aborted", "AbortError"));
        controller.signal.addEventListener("abort", rejectAbort, { once: true });
        detach = () => controller.signal.removeEventListener("abort", rejectAbort);
    });
    if (signal?.aborted) abort();
    else signal?.addEventListener("abort", abort, { once: true });
    const timer = setTimeout(abort, 10_000);
    try {
        return await Promise.race([controller.signal.aborted ? cancelled : read(controller.signal), cancelled]);
    } finally {
        clearTimeout(timer);
        detach();
        signal?.removeEventListener("abort", abort);
    }
}

// Validate outside get(), whose legacy empty-read compatibility accepts HTTP 204.
export function getOperation(
    id: string,
    read: (value: unknown) => Operation,
    signal?: AbortSignal,
): Promise<Operation> {
    return operationRead(
        async (signal) => read(await get(`${API_BASE}/operations/${encodeURIComponent(id)}`, undefined, signal)),
        signal,
    );
}
