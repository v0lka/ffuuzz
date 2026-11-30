import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { getRecording, getRecordingEntries } from "../recordings";
import { recordingEntryID, recordingEntryPageFixture } from "@/test/recording-entry-fixtures";

const fetcher = vi.fn();
const reply = (data: unknown, status = 200) => new Response(JSON.stringify(data), { status });
beforeEach(() => { fetcher.mockReset(); vi.stubGlobal("fetch", fetcher); });
afterEach(() => vi.unstubAllGlobals());

describe("bounded recording entry API", () => {
    it("requests one bounded page with an AbortSignal and independent metadata", async () => {
        const controller = new AbortController();
        fetcher.mockResolvedValueOnce(reply(recordingEntryPageFixture()));
        await expect(getRecordingEntries(recordingEntryID, undefined, controller.signal)).resolves.toEqual(recordingEntryPageFixture());
        expect(fetcher).toHaveBeenCalledExactlyOnceWith(`/api/v1/recordings/${recordingEntryID}/entries?limit=20&offset=0&max_body_bytes=65536`, expect.objectContaining({ method: "GET", signal: controller.signal }));
    });

    it("accepts a custom bounded page and the highest supported offset", async () => {
        const page = { ...recordingEntryPageFixture(40, 43, 3), max_body_bytes: 7 };
        fetcher.mockResolvedValueOnce(reply(page));
        await expect(getRecordingEntries(recordingEntryID, { limit: 3, offset: 40, max_body_bytes: 7 })).resolves.toEqual(page);
        expect(fetcher.mock.calls[0]![0]).toContain("limit=3&offset=40&max_body_bytes=7");
        fetcher.mockResolvedValueOnce(reply({ ...recordingEntryPageFixture(1_000_000), max_body_bytes: 1 }));
        await expect(getRecordingEntries(recordingEntryID, { limit: 50, offset: 1_000_000, max_body_bytes: 1 })).resolves.toMatchObject({ offset: 1_000_000, items: [] });
    });

    it.each([
        { limit: 0 }, { limit: 51 }, { limit: 1.5 }, { limit: Infinity },
        { offset: -1 }, { offset: 1_000_001 }, { offset: 0.5 }, { offset: NaN },
        { max_body_bytes: 0 }, { max_body_bytes: 65_537 }, { max_body_bytes: 0.5 },
    ])("rejects invalid request limits before fetching: %j", async params => {
        await expect(getRecordingEntries(recordingEntryID, params)).rejects.toThrow("supported limits");
        expect(fetcher).not.toHaveBeenCalled();
    });

    const first = recordingEntryPageFixture();
    it.each([
        null, [], {}, { ...first, recording_id: "another-recording" }, { ...first, offset: 20 },
        { ...first, offset: -1 }, { ...first, offset: "0" }, { ...first, offset: undefined },
        { ...first, max_body_bytes: 0 }, { ...first, max_body_bytes: 65_535 }, { ...first, max_body_bytes: undefined },
        { ...first, next_offset: 0 }, { ...first, next_offset: 19 }, { ...first, next_offset: 21 }, { ...first, next_offset: -1 },
        { ...first, items: first.items.slice(0, 19) }, { ...first, items: [...first.items, first.items[0]] },
        { ...first, items: null }, { ...first, items: [{ ...first.items[0], response: { status: 200 } }] },
    ])("rejects mismatched page identities, cursors and malformed entries (%j)", async value => {
        fetcher.mockResolvedValueOnce(reply(value));
        await expect(getRecordingEntries(recordingEntryID)).rejects.toThrow("invalid recording entry page");
        expect(fetcher).toHaveBeenCalledOnce();
    });

    it("rejects a cursor beyond the supported offset range", async () => {
        fetcher.mockResolvedValueOnce(reply(recordingEntryPageFixture(1_000_000, 1_000_021)));
        await expect(getRecordingEntries(recordingEntryID, { offset: 1_000_000 })).rejects.toThrow("cursor");
    });

    it("accepts terminal short or nil-item pages, but never an empty acknowledgement", async () => {
        fetcher.mockResolvedValueOnce(reply(recordingEntryPageFixture(40)));
        await expect(getRecordingEntries(recordingEntryID, { offset: 40 })).resolves.toMatchObject({ items: expect.any(Array), offset: 40 });
        fetcher.mockResolvedValueOnce(reply({ ...recordingEntryPageFixture(60), items: null }));
        await expect(getRecordingEntries(recordingEntryID, { offset: 60 })).resolves.toMatchObject({ items: [], offset: 60 });
        fetcher.mockResolvedValueOnce(new Response(null, { status: 204 }));
        await expect(getRecordingEntries(recordingEntryID)).rejects.toThrow("invalid recording entry page");
    });

    it("preserves literal preview bytes, missing versus empty bodies, and truncation flags", async () => {
        const page = recordingEntryPageFixture(40);
        const literal = '{ "n":9007199254740993,"n":1.00,"s":"<img src=x>" }\r\n';
        page.items[0]!.request = { ...page.items[0]!.request, body_b64: btoa(literal), body_truncated: true };
        page.items[0]!.response = { status: 200, body_b64: "", body_truncated: true };
        page.items[1]!.request = { method: "GET", path: "/missing", body_truncated: false };
        fetcher.mockResolvedValueOnce(reply(page));
        const result = await getRecordingEntries(recordingEntryID, { offset: 40 });
        expect(atob(result.items[0]!.request.body_b64!)).toBe(literal);
        expect(result.items[0]!.response).toMatchObject({ body_b64: "", body_truncated: true });
        expect(result.items[1]!.request.body_b64).toBeUndefined();
    });

    it("preserves cancellation instead of returning an empty page", async () => {
        fetcher.mockImplementation((_url: string, init: RequestInit) => new Promise((_resolve, reject) => init.signal!.addEventListener("abort", () => reject(new DOMException("Aborted", "AbortError")))));
        const controller = new AbortController();
        const request = getRecordingEntries(recordingEntryID, undefined, controller.signal);
        controller.abort();
        await expect(request).rejects.toMatchObject({ name: "AbortError" });
    });

    it("retains an actionable legacy oversized-recording error without retry or fallback", async () => {
        fetcher.mockResolvedValueOnce(reply({ error: "RECORDING_TOO_LARGE", message: "Use /entries for paginated recording previews", request_id: "recording-large" }, 413));
        await expect(getRecording(recordingEntryID, true, 65_536)).rejects.toMatchObject({ status: 413, code: "RECORDING_TOO_LARGE", requestId: "recording-large" });
        expect(fetcher).toHaveBeenCalledOnce();
    });
});
