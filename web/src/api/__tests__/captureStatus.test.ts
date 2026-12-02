import actualWireJSON from "@/test/capture-wire.json?raw";
import { afterEach, describe, expect, it, vi } from "vitest";
import { getCaptureStatus, readCaptureStatus } from "@/api/captureStatus";
import { setAPIToken } from "@/api/access";
import { captureStatusFixture as snapshot, emptyCaptureFixture, unavailableCaptureFixture } from "@/test/capture-fixtures";

const respond = (value: unknown, status = 200) => vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(status === 204 ? null : JSON.stringify(value), { status })));
afterEach(() => { setAPIToken(""); vi.unstubAllGlobals(); });

// Generated structural checks and acknowledgement identities reject misleading counters.
describe("capture status API", () => {
    it.each(Object.entries(JSON.parse(actualWireJSON) as Record<string, unknown>))("reads the actual Go HTTP %s response", async (_name, value) => {
        respond(value); expect(await getCaptureStatus()).toEqual(value);
    });
    it.each([snapshot, emptyCaptureFixture, unavailableCaptureFixture])("reads a valid wire snapshot %#", async value => {
        respond(value); expect(await getCaptureStatus()).toEqual(value);
    });
    it("uses the normal API path, access token and supplied cancellation signal", async () => {
        setAPIToken("capture-read-token"); respond(snapshot);
        const controller = new AbortController(); await getCaptureStatus(controller.signal);
        expect(fetch).toHaveBeenCalledWith("/api/v1/recordings/capture-status", expect.objectContaining({ method: "GET", signal: controller.signal }));
        const [, init] = vi.mocked(fetch).mock.calls[0]!;
        expect(new Headers(init?.headers).get("Authorization")).toBe("Bearer capture-read-token");
    });
    it("drops unrecognized diagnostic fields instead of caching private errors", async () => {
        respond({ ...snapshot, url: "https://private.test/?token=SECRET", error: "PRIVATE_DATABASE_PATH", failures: { ...snapshot.failures, private_error: "PRIVATE_TOKEN" } });
        expect(await getCaptureStatus()).toEqual(snapshot);
    });
    it.each([
        null, [], {}, { ...snapshot, available: "true" }, { ...snapshot, since: "not-a-date" },
        { ...snapshot, attempted: "9" }, { ...snapshot, saved: -1, attempted: 4 },
        { ...snapshot, attempted: Number.MAX_SAFE_INTEGER + 1 }, { ...snapshot, in_flight: 0.5, attempted: 7.5 },
        { ...snapshot, failed: 4, attempted: 10 }, { ...snapshot, attempted: 8 },
        { ...snapshot, failures: null }, { ...snapshot, failures: { ...snapshot.failures, closed: undefined } },
        { ...snapshot, failures: { ...snapshot.failures, closed: -1, write_error: 3 } },
        { ...snapshot, last_failure_reason: "PRIVATE_DATABASE_ERROR" }, { ...snapshot, last_failure_at: "broken" },
    ])("rejects malformed or inconsistent capture metadata %#", async value => {
        respond(value); await expect(getCaptureStatus()).rejects.toThrow("invalid traffic capture status");
    });
    it("does not turn HTTP 204 into an all-zero available snapshot", async () => {
        respond(undefined, 204); await expect(getCaptureStatus()).rejects.toThrow();
    });
    it.each([401, 403, 503])("preserves HTTP %s as a read error", async status => {
        respond({ error: "CAPTURE_UNAVAILABLE", message: "Could not read capture state", request_id: "capture-read" }, status);
        await expect(getCaptureStatus()).rejects.toMatchObject({ status, code: "CAPTURE_UNAVAILABLE", requestId: "capture-read" });
    });
    it("accepts a reset process snapshot instead of retaining old counter maxima", () => {
        const restarted = { ...emptyCaptureFixture, since: "2026-10-19T11:00:00Z" };
        expect(readCaptureStatus(restarted)).toEqual(restarted);
    });
});
