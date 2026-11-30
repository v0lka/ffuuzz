import { act, renderHook } from "@testing-library/react";
import { focusManager, onlineManager, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { queryKeys, useRecordings } from "../queries";
import { recordingFixture } from "@/test/api-fixtures";
import type { RecordingSession } from "@/types/api";
import type { RecordingListParams } from "@/api/recordings";

const fetcher = vi.fn();
const base = Date.parse("2026-10-23T10:00:00Z");
const { entries: _entries, ...metadata } = recordingFixture;
let rows: RecordingSession[], failed: boolean, client: QueryClient;
const times: number[] = [];
const tick = async (ms = 1) => { await act(async () => { await vi.advanceTimersByTimeAsync(ms); }); };
const until = (ms: number) => tick(base + ms - Date.now());
const wrapper = ({ children }: { children: React.ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>;
function show(params?: RecordingListParams) {
    return renderHook(({ filter }) => useRecordings(filter), { wrapper, initialProps: { filter: params } });
}
beforeEach(() => {
    vi.useFakeTimers(); vi.setSystemTime(base); focusManager.setFocused(true); onlineManager.setOnline(true);
    client = new QueryClient({ defaultOptions: { queries: { retry: 1, gcTime: Infinity } } });
    rows = [{ ...metadata, entry_count: 1 }]; failed = false; times.length = 0;
    fetcher.mockReset().mockImplementation(async () => {
        times.push(Date.now() - base);
        return new Response(JSON.stringify(failed ? { error: "TEMPORARY", message: "Read unavailable", request_id: "poll-read" } : rows), { status: failed ? 503 : 200 });
    }); vi.stubGlobal("fetch", fetcher);
});
afterEach(() => { client.clear(); focusManager.setFocused(undefined); onlineManager.setOnline(true); vi.useRealTimers(); vi.unstubAllGlobals(); });

describe("adaptive recording catalogue polling", () => {
    it("backs off unchanged responses to ten seconds without overlapping or stopping observation", async () => {
        const view = show(); await tick();
        for (const [at, count] of [[999, 1], [1000, 2], [2999, 2], [3000, 3], [7000, 4], [15000, 5], [25000, 6], [35000, 7]] as const) {
            await until(at); expect(fetcher).toHaveBeenCalledTimes(count);
        }
        expect(times).toEqual([0, 1000, 3000, 7000, 15000, 25000, 35000]);
        expect(view.result.current.data).toEqual(rows); view.unmount();
    });
    it("returns to one-second reads when appended exchanges change an existing recording", async () => {
        const view = show(); await tick(); await until(3000);
        rows = [{ ...metadata, entry_count: 2 }]; await until(7000); await tick();
        expect(view.result.current.data?.[0]?.entry_count).toBe(2);
        rows = [{ ...metadata, entry_count: 3 }]; await until(8000);
        rows = [{ ...metadata, entry_count: 4 }]; await until(9000); await tick();
        expect(times.slice(-3)).toEqual([7000, 8000, 9000]); expect(view.result.current.data?.[0]?.entry_count).toBe(4); view.unmount();
    });
    it.each(["new recording", "purpose edit", "deletion"] as const)("restores fast reads after a %s", async change => {
        const view = show(); await tick(); await until(3000);
        rows = change === "new recording" ? [...rows, { ...metadata, id: "recording-2", entry_count: 1 }]
            : change === "purpose edit" ? [{ ...rows[0]!, kind: "scenario" }] : [];
        await until(7000); await tick(); expect(view.result.current.data).toEqual(rows);
        await until(8000); expect(times.slice(-2)).toEqual([7000, 8000]); view.unmount();
    });
    it("bounds repeated errors at thirty seconds and restores fast reads on recovery", async () => {
        failed = true; const view = show(); await tick();
        expect(view.result.current.error).toMatchObject({ code: "TEMPORARY" });
        for (const [at, count] of [[1999, 1], [2000, 2], [6000, 3], [14000, 4], [30000, 5], [60000, 6]] as const) {
            await until(at); expect(fetcher).toHaveBeenCalledTimes(count);
        }
        expect(times).toEqual([0, 2000, 6000, 14000, 30000, 60000]);
        failed = false; await until(90000); await tick(); expect(view.result.current.error).toBeNull(); expect(view.result.current.data).toEqual(rows);
        await until(91000); expect(times.slice(-2)).toEqual([90000, 91000]); view.unmount();
    });
    it("keeps the last successful rows through an error, then recovers even when the rows are unchanged", async () => {
        const view = show(); await tick(); const previous = view.result.current.data;
        expect(view.result.current.error).toBeNull();
        failed = true; await until(1000); await tick();
        expect(view.result.current.data).toBe(previous); expect(view.result.current.error).toBeTruthy();
        failed = false; await until(3000); await tick(); expect(view.result.current.data).toBe(previous); expect(view.result.current.error).toBeNull();
        await until(4000); expect(times).toEqual([0, 1000, 3000, 4000]); view.unmount();
    });
    it("invalidates immediately at the slow interval and resets the next poll to one second", async () => {
        const view = show({ host: "example.test" }); await tick(); await until(15000);
        const count = fetcher.mock.calls.length;
        await act(async () => { await client.invalidateQueries({ queryKey: queryKeys.recordings.all }); });
        expect(fetcher).toHaveBeenCalledTimes(count + 1);
        await until(16000); expect(fetcher).toHaveBeenCalledTimes(count + 2); view.unmount();
    });
    it("resets cadence and preserves filter parameters when switching to another list", async () => {
        const view = show({ host: "first.test", offset: 50 }); await tick(); await until(15000);
        const count = fetcher.mock.calls.length;
        view.rerender({ filter: { host: "second.test", offset: 0 } }); await tick();
        expect(fetcher).toHaveBeenCalledTimes(count + 1); expect(fetcher.mock.calls[count]![0]).toContain("host=second.test"); expect(fetcher.mock.calls[count]![0]).toContain("offset=0");
        await tick(1000); expect(fetcher).toHaveBeenCalledTimes(count + 2); view.unmount();
    });
    it("aborts an obsolete filter read and ignores its late response", async () => {
        let finish!: (response: Response) => void;
        fetcher.mockImplementationOnce(() => new Promise<Response>(resolve => { finish = resolve; }));
        const view = show({ host: "old.test" }); await tick(); const signal = fetcher.mock.calls[0]![1].signal as AbortSignal;
        view.rerender({ filter: { host: "new.test" } }); await tick();
        expect(signal.aborted).toBe(true); expect(view.result.current.data).toEqual(rows);
        await act(async () => finish(new Response(JSON.stringify([{ ...metadata, id: "late-old-row", entry_count: 99 }]))));
        expect(view.result.current.data).toEqual(rows); view.unmount();
    });
    it("does not overlap a pending read and aborts it on unmount without scheduling more requests", async () => {
        fetcher.mockImplementation(() => new Promise(() => {}));
        const view = show(); await tick(30000); expect(fetcher).toHaveBeenCalledOnce();
        const signal = fetcher.mock.calls[0]![1].signal as AbortSignal; view.unmount(); expect(signal.aborted).toBe(true);
        await tick(60000); expect(fetcher).toHaveBeenCalledOnce();
    });
    it("pauses interval reads while the page is unfocused and resumes through ordinary focus recovery", async () => {
        const view = show(); await tick(); focusManager.setFocused(false); await tick(30000);
        expect(fetcher).toHaveBeenCalledOnce(); focusManager.setFocused(true); await tick(); expect(fetcher).toHaveBeenCalledTimes(2); view.unmount();
    });
});
