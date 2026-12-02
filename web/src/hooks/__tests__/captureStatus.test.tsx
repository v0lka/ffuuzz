import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, renderHook } from "@testing-library/react";
import { focusManager, onlineManager, QueryClientProvider } from "@tanstack/react-query";
import { captureStatusKey, CAPTURE_STATUS_INTERVAL_MS, useCaptureStatus } from "@/hooks/captureStatus";
import { captureStatusFixture as snapshot, emptyCaptureFixture, unavailableCaptureFixture } from "@/test/capture-fixtures";
import { createTestQueryClient } from "@/test/test-utils";

const fetcher = vi.fn();
const reply = (value: unknown, status = 200) => new Response(JSON.stringify(value), { status });
const tick = async (ms = 1) => { await act(async () => { await vi.advanceTimersByTimeAsync(ms); }); };
function setup() {
    const client = createTestQueryClient();
    const wrapper = ({ children }: { children: React.ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>;
    return { client, ...renderHook(useCaptureStatus, { wrapper }) };
}
beforeEach(() => {
    vi.useFakeTimers(); focusManager.setFocused(true);
    fetcher.mockReset().mockImplementation(async () => reply(snapshot)); vi.stubGlobal("fetch", fetcher);
});
afterEach(() => { focusManager.setFocused(undefined); onlineManager.setOnline(true); vi.useRealTimers(); vi.unstubAllGlobals(); });

// Polling observes one process; errors and unavailable providers require deliberate recovery.
describe("capture status read lifecycle", () => {
    it("polls at five-second intervals and stops after unmount", async () => {
        const view = setup(); await tick(); expect(fetcher).toHaveBeenCalledTimes(1);
        await tick(CAPTURE_STATUS_INTERVAL_MS - 2); expect(fetcher).toHaveBeenCalledTimes(1);
        await tick(2); expect(fetcher).toHaveBeenCalledTimes(2);
        view.unmount(); await tick(30_000); expect(fetcher).toHaveBeenCalledTimes(2); view.client.clear();
    });
    it("pauses polling in a hidden tab and resumes at the normal interval", async () => {
        const view = setup(); await tick();
        focusManager.setFocused(false); await tick(30_000); expect(fetcher).toHaveBeenCalledTimes(1);
        focusManager.setFocused(true); await tick(); expect(fetcher).toHaveBeenCalledTimes(1);
        await tick(CAPTURE_STATUS_INTERVAL_MS); expect(fetcher).toHaveBeenCalledTimes(2);
        view.unmount(); view.client.clear();
    });
    it.each(["HTTP failure", "invalid counters"])("retains the last snapshot and stops automatic reads after %s", async failure => {
        const view = setup(); await tick();
        fetcher.mockResolvedValueOnce(failure === "HTTP failure" ? reply({ error: "UNAVAILABLE", message: "PRIVATE_ERROR", request_id: "capture-status" }, 503) : reply({ ...snapshot, attempted: 1 }));
        await tick(CAPTURE_STATUS_INTERVAL_MS); expect(view.result.current.error).toBeTruthy(); expect(view.result.current.data).toEqual(snapshot);
        await tick(30_000); focusManager.setFocused(false); focusManager.setFocused(true); onlineManager.setOnline(false); onlineManager.setOnline(true); await tick();
        expect(fetcher).toHaveBeenCalledTimes(2);
        act(() => view.result.current.refresh()); await tick(); expect(fetcher).toHaveBeenCalledTimes(3); expect(view.result.current.error).toBeNull();
        expect(view.client.getQueryData(captureStatusKey)).toEqual(snapshot);
        view.unmount(); view.client.clear();
    });
    it("shows unavailable metadata without polling it or inventing a successful zero snapshot", async () => {
        fetcher.mockResolvedValueOnce(reply(unavailableCaptureFixture)); const view = setup(); await tick();
        expect(view.result.current.data?.available).toBe(false); await tick(30_000); expect(fetcher).toHaveBeenCalledTimes(1);
        act(() => view.result.current.refresh()); await tick(); expect(view.result.current.data).toEqual(snapshot);
        view.unmount(); view.client.clear();
    });
    it("bounds repeated manual refresh and does not overlap a pending HTTP request", async () => {
        const view = setup(); await tick();
        fetcher.mockImplementation(async () => reply(unavailableCaptureFixture));
        act(() => { for (let i = 0; i < 10; i++) view.result.current.refresh(); }); await tick();
        expect(fetcher).toHaveBeenCalledTimes(2); expect(view.result.current.refreshDisabled).toBe(true);
        act(() => { for (let i = 0; i < 10; i++) view.result.current.refresh(); }); await tick(999); expect(fetcher).toHaveBeenCalledTimes(2);
        act(() => view.result.current.refresh()); await tick(); expect(fetcher).toHaveBeenCalledTimes(3);
        view.unmount(); view.client.clear();
    });
    it("does not issue a manual read while the document is hidden", async () => {
        const view = setup(); await tick();
        vi.spyOn(document, "visibilityState", "get").mockReturnValue("hidden");
        act(() => view.result.current.refresh()); await tick(); expect(fetcher).toHaveBeenCalledTimes(1);
        vi.restoreAllMocks(); view.unmount(); view.client.clear();
    });
    it("does not invalidate capture counts after a catalogue import or delete", async () => {
        const view = setup(); await tick();
        await act(async () => { await view.client.invalidateQueries({ queryKey: ["recordings"] }); }); await tick();
        expect(fetcher).toHaveBeenCalledTimes(1);
        fetcher.mockResolvedValueOnce(reply({ ...emptyCaptureFixture, since: "2026-10-19T11:00:00Z" }));
        await tick(CAPTURE_STATUS_INTERVAL_MS); expect(view.result.current.data?.failed).toBe(0); expect(view.result.current.data?.since).toBe("2026-10-19T11:00:00Z");
        view.unmount(); view.client.clear();
    });
});
