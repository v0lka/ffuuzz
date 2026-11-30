import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { getRecordingsTreePage } from "../recordings";
import { recordingTreePages } from "@/test/recording-tree-fixtures";

const fetcher = vi.fn();
const reply = (value: unknown, status = 200) => new Response(JSON.stringify(value), { status });
beforeEach(() => { fetcher.mockReset(); vi.stubGlobal("fetch", fetcher); });
afterEach(() => vi.unstubAllGlobals());

describe("recording tree page API", () => {
    it("uses the bounded route with the page offset and cancellation signal", async () => {
        const controller = new AbortController(); fetcher.mockResolvedValueOnce(reply(recordingTreePages[1]));
        await expect(getRecordingsTreePage(50, controller.signal)).resolves.toEqual(recordingTreePages[1]);
        expect(fetcher).toHaveBeenCalledExactlyOnceWith("/api/v1/recordings/tree/page?limit=50&offset=50", expect.objectContaining({ method: "GET", signal: controller.signal }));
    });
    it.each([null, [], {}, { items: [], counts_scope: "all" }, { items: {}, counts_scope: "page" },
        { ...recordingTreePages[0], next_offset: 0 }, { ...recordingTreePages[0], next_offset: 51 }, { ...recordingTreePages[0], next_offset: -1 },
        { items: [], counts_scope: "page", next_offset: 50 }, { ...recordingTreePages[0], items: [{ ...recordingTreePages[0]!.items[0], recording_count: -1 }] },
    ])("rejects an invalid page envelope or non-progressing cursor (%j)", async value => {
        fetcher.mockResolvedValueOnce(reply(value));
        await expect(getRecordingsTreePage()).rejects.toThrow("invalid recording tree page");
        expect(fetcher).toHaveBeenCalledOnce();
    });
    it("accepts a terminal empty page and normalizes nil Go collections", async () => {
        fetcher.mockResolvedValueOnce(reply({ items: null, counts_scope: "page" }));
        await expect(getRecordingsTreePage()).resolves.toEqual({ items: [], counts_scope: "page" });
    });
    it("does not treat an empty HTTP acknowledgement as an empty tree", async () => {
        fetcher.mockResolvedValueOnce(new Response(null, { status: 204 }));
        await expect(getRecordingsTreePage()).rejects.toThrow();
    });
});
