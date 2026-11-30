import { API_BASE, get } from "./client";
import { captureFailureReasonValues, isCaptureStatus, type CaptureStatus } from "@/types/control-api.generated";

// Shape checks are generated; acknowledgement invariants are application semantics.
export function readCaptureStatus(value: unknown): CaptureStatus {
    const invalid = () => new Error("The server returned invalid traffic capture status.");
    if (!isCaptureStatus(value)) throw invalid();
    const counts = [
        value.attempted,
        value.saved,
        value.failed,
        value.in_flight,
        ...captureFailureReasonValues.map((reason) => value.failures[reason]),
    ];
    if (
        counts.some((count) => count < 0) ||
        value.attempted !== value.saved + value.failed + value.in_flight ||
        value.failed !== captureFailureReasonValues.reduce((sum, reason) => sum + value.failures[reason], 0)
    )
        throw invalid();

    // Cache only the public projection; unknown diagnostic fields never enter the view.
    const { available, since, attempted, saved, failed, in_flight, last_failure_at, last_failure_reason } = value;
    const failures = Object.fromEntries(
        captureFailureReasonValues.map((reason) => [reason, value.failures[reason]]),
    ) as CaptureStatus["failures"];
    return {
        available,
        since,
        attempted,
        saved,
        failed,
        in_flight,
        failures,
        ...(last_failure_at !== undefined ? { last_failure_at } : {}),
        ...(last_failure_reason !== undefined ? { last_failure_reason } : {}),
    };
}

// A missing snapshot is an error, rather than an invented all-zero status.
export async function getCaptureStatus(signal?: AbortSignal): Promise<CaptureStatus> {
    return readCaptureStatus(await get(`${API_BASE}/recordings/capture-status`, undefined, signal));
}
