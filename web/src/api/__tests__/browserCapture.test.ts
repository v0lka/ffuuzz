import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { getBrowserAvailability, getBrowserCapture, getBrowserCaptureRecordings, getBrowserCaptures, startBrowserCapture, stopBrowserCapture } from "../browserCapture";
import { browserRecordingID, browserSessionFixture, browserSessionID } from "@/test/browser-capture-fixtures";

const fetcher = vi.fn();
const reply = (body: unknown, status = 200) => new Response(status === 204 ? null : JSON.stringify(body), { status });
beforeEach(() => { fetcher.mockReset(); vi.stubGlobal("fetch", fetcher); });
afterEach(() => { vi.unstubAllGlobals(); });
it("accepts missing Chrome as availability data and uses no installation route", async () => {
    fetcher.mockResolvedValue(reply({ available: false, code: "CHROME_NOT_FOUND" }));
    expect(await getBrowserAvailability()).toEqual({ available: false, code: "CHROME_NOT_FOUND" });
    expect(fetcher.mock.calls[0]![0]).toBe("/api/v1/browser-capture/availability");
    expect(fetcher.mock.calls).toHaveLength(1);
});
it("rejects contradictory availability and normalizes nullable page lists from the generated contract", async () => {
    fetcher.mockResolvedValue(reply({ available: true, code: "CHROME_INVALID" }));
    await expect(getBrowserAvailability()).rejects.toThrow("availability");
    fetcher.mockImplementation(async () => reply({ items: null, limit: 10, offset: 0, has_more: false }));
    expect((await getBrowserCaptures(0, 10)).items).toEqual([]);
    expect((await getBrowserCaptureRecordings(browserSessionID, 0, 10)).items).toEqual([]);
});
it("requires a matching 202 acknowledgement and retains the client ID in the exact Start body", async () => {
    const config = { id: browserSessionID, target_url: "https://shop.example.test/products", allowed_origins: ["https://shop.example.test"] };
    fetcher.mockImplementation(async () => reply(browserSessionFixture(), 202));
    await startBrowserCapture(config); await stopBrowserCapture(browserSessionID);
    expect(JSON.parse(fetcher.mock.calls[0]![1].body)).toEqual(config);
    expect(fetcher.mock.calls[1]![0]).toBe(`/api/v1/browser-capture/sessions/${browserSessionID}/stop`);
    fetcher.mockResolvedValue(reply(browserSessionFixture(), 200));
    await expect(startBrowserCapture(config)).rejects.toThrow("acknowledgement");
    fetcher.mockResolvedValue(reply(browserSessionFixture({ id: browserRecordingID }), 202));
    await expect(stopBrowserCapture(browserSessionID)).rejects.toThrow("different browser");
});
it("rejects unavailable counters, unknown states, mismatched identities and empty session bodies", async () => {
    for (const body of [browserSessionFixture({ status: "imagined" as never }), browserSessionFixture({ stats: { ...browserSessionFixture().stats, saved: -1 } }), browserSessionFixture({ id: browserRecordingID }), undefined]) {
        fetcher.mockResolvedValue(reply(body, body ? 200 : 204));
        await expect(getBrowserCapture(browserSessionID)).rejects.toThrow();
    }
});
it("opens valid UUIDv7 sessions and recordings supplied through REST", async () => {
    const id = "019a4512-7000-7000-8000-000000000001";
    fetcher.mockResolvedValue(reply(browserSessionFixture({ id })));
    expect((await getBrowserCapture(id)).id).toBe(id);
    fetcher.mockResolvedValue(reply({ items: [{ id, recording_id: id, body_truncated: false, created_at: browserSessionFixture().created_at }], limit: 10, offset: 0, has_more: false }));
    expect((await getBrowserCaptureRecordings(id, 0, 10)).items[0]!.recording_id).toBe(id);
});
it("retains empty page envelopes and deleted recording membership, checking exact bounds", async () => {
    fetcher.mockResolvedValue(reply({ items: [], limit: 10, offset: 10, has_more: false }));
    expect(await getBrowserCaptures(10, 10)).toEqual({ items: [], limit: 10, offset: 10, has_more: false });
    fetcher.mockImplementation(async () => reply({ items: [{ id: browserRecordingID, recording_id: null, body_truncated: false, created_at: browserSessionFixture().created_at }], limit: 10, offset: 0, has_more: false }));
    expect((await getBrowserCaptureRecordings(browserSessionID, 0, 10)).items[0]!.recording_id).toBeNull();
    await expect(getBrowserCaptureRecordings(browserSessionID, 10, 10)).rejects.toThrow("page");
});
