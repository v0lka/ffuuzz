import { ApiClientError } from "@/api/client";
import type { BrowserCaptureConfig } from "@/types/browserCapture";

export function isMissingBrowserCapture(error: unknown): boolean {
    return error instanceof ApiClientError && error.status === 404 && error.code === "BROWSER_CAPTURE_NOT_FOUND";
}

function httpURL(value: string): URL {
    if (/[\x00-\x1f\x7f\\]/.test(value)) throw new Error("The address contains unsupported characters.");
    const url = new URL(value);
    if (!["http:", "https:"].includes(url.protocol) || url.username || url.password)
        throw new Error("Use an HTTP(S) address without credentials.");
    return url;
}

// Every origin is visible and explicit; URL paths never expand an origin allowlist.
export function browserCaptureDraft(target: string, origins: string): Omit<BrowserCaptureConfig, "id"> {
    let url: URL;
    try {
        url = httpURL(target.trim());
    } catch {
        throw new Error("Enter a valid HTTP(S) target URL without credentials.");
    }
    const allowed = origins
        .split(/\r?\n/)
        .map((value) => value.trim())
        .filter(Boolean)
        .map((value) => {
            try {
                const origin = httpURL(value);
                if (origin.pathname !== "/" || origin.search || origin.hash || /[?#]/.test(value)) throw new Error();
                return origin.origin;
            } catch {
                throw new Error(
                    "Allowed origins must contain only scheme, host and optional port, without paths, queries or credentials.",
                );
            }
        });
    const unique = [...new Set(allowed)];
    if (url.href.length > 8192 || unique.length > 17)
        throw new Error("Use a target URL up to 8192 characters and no more than 17 allowed origins.");
    if (!unique.includes(url.origin)) throw new Error(`Include the target origin ${url.origin} in Allowed origins.`);
    return { target_url: url.href, allowed_origins: unique };
}

export function captureOrigin(value: string): string {
    try {
        return httpURL(value).origin;
    } catch {
        return "Unavailable origin";
    }
}

// Diagnostics may be server supplied; show only bounded codes, never private URL fragments.
export function captureReason(value?: string): string {
    return value && /^[a-zA-Z][a-zA-Z0-9_]{0,63}$/.test(value) ? value : "Reason not available";
}
export function captureReasonLabel(value?: string): string {
    const labels: Record<string, string> = {
        USER_STOP: "Recording was stopped by the user.",
        BROWSER_EXITED: "The test browser was closed.",
        SERVER_RESTARTED: "FFUUZZ restarted. This session was not resumed automatically.",
        APPLICATION_EXIT: "FFUUZZ was closed.",
        CHROME_NOT_FOUND: "Google Chrome was not found.",
        CHROME_INVALID: "The installed Chrome could not be verified.",
        CHROME_UNSUPPORTED: "This Chrome version or platform is not supported.",
        CHROME_LAUNCH_FAILED: "Chrome could not be launched.",
        CHROME_EXIT_FAILED: "The test browser exited unexpectedly.",
        SCOPE_DENIED: "The origin is outside the allowlist.",
        WEBSOCKET_UNSUPPORTED: "WebSocket messages cannot be captured.",
        CAPTURE_WRITE_FAILED: "Some traffic could not be saved.",
        STORAGE_LIMIT: "The storage limit was reached.",
        DURATION_LIMIT: "The recording duration limit was reached.",
        REQUEST_LIMIT: "The request limit was reached.",
        PROFILE_CREATE_FAILED: "The temporary browser profile could not be created.",
        PROFILE_CLEANUP_FAILED: "The temporary browser profile could not be removed.",
        PROXY_START_FAILED: "The recording proxy could not be started.",
        PROXY_FAILED: "The recording proxy stopped unexpectedly.",
        SESSION_WRITE_FAILED: "The session state could not be saved.",
        SESSION_FINALIZATION_FAILED: "Final session state could not be confirmed.",
    };
    return value && Object.prototype.hasOwnProperty.call(labels, value) ? labels[value]! : captureReason(value);
}
export function browserAvailabilityMessage(code?: string) {
    if (code === "BROWSER_CAPTURE_UNAVAILABLE")
        return "Test-browser capture is unavailable for this runtime. Check the current session and FFUUZZ runtime, then check again.";
    if (code === "CHROME_UNSUPPORTED")
        return "This Chrome version or platform is not supported for test-browser capture.";
    if (code?.includes("NOT_FOUND") || code?.includes("NOT_INSTALLED"))
        return "Google Chrome was not found. Install it separately when ready, then check again. No automatic download or installation.";
    if (code?.includes("VERIF") || code?.includes("UNSUPPORTED") || code?.includes("INVALID"))
        return "Chrome could not be verified for capture. Check the installed browser, then check again.";
    return "A verified Google Chrome installation is required. Check browser availability before starting.";
}
export function browserCommandMessage(error: unknown): string {
    if (!(error instanceof ApiClientError))
        return "The command response could not be verified. Its outcome is unknown; check this session before retrying the same command.";
    if (error.status === 401 || error.status === 403)
        return "API access is required. Restore access, then check this same session. The command outcome has not been confirmed.";
    if (error.status === 409)
        return "This ID conflicts with saved settings or another session is active. Check saved sessions; do not change the settings of this attempt.";
    if (error.code.includes("NOT_FOUND") && error.code.includes("CHROME"))
        return browserAvailabilityMessage(error.code);
    if (error.code.includes("VERIF")) return browserAvailabilityMessage(error.code);
    if (error.code === "CHROME_INVALID" || error.code === "CHROME_UNSUPPORTED")
        return browserAvailabilityMessage(error.code);
    if (error.code === "CHROME_LAUNCH_FAILED")
        return "Chrome could not be launched. Check this session's saved state before trying another recording.";
    return `The command was not confirmed (${captureReason(error.code)}). Check this session before retrying the same command.`;
}

export function browserRejectedStartMessage(error: ApiClientError): string {
    if (error.status === 401 || error.status === 403)
        return "Start was not accepted. Restore API access before trying again.";
    if (error.code === "BROWSER_CAPTURE_BUSY")
        return "Another browser session is active. Open Saved browser sessions to inspect or stop it before starting a new recording.";
    if (error.status === 409)
        return "Start conflicts with an existing session or saved settings. Inspect saved sessions before a new attempt.";
    return "Start was not accepted. Review the target URL and explicit allowed origins, then submit corrected settings as a new attempt.";
}
