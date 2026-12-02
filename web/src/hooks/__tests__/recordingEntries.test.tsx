import { act, renderHook, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { queryKeys, useRecordingEntries } from "../queries";
import { recordingEntryID, recordingEntryPageFixture } from "@/test/recording-entry-fixtures";

const fetcher = vi.fn();
const reply = (body: unknown) => new Response(JSON.stringify(body));
beforeEach(() => { fetcher.mockReset(); vi.stubGlobal("fetch", fetcher); });
afterEach(() => vi.unstubAllGlobals());
function setup(initial = { id: recordingEntryID, offset: 0 }) {
    // Override the app's default retention to prove that entry previews still stay bounded.
    const client = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: Infinity, staleTime: 60_000 } } });
    const wrapper = ({ children }: { children: React.ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>;
    return { client, ...renderHook(({ id, offset }) => useRecordingEntries(id, offset), { wrapper, initialProps: initial }) };
}
const entryQueries = (client: QueryClient) => client.getQueryCache().findAll({ queryKey: ["recordings", "entries"] });

describe("bounded recording entry cache", () => {
    it("retains only the observed page and never substitutes metadata or legacy previews", async () => {
        fetcher.mockImplementation(async (url: string) => reply(recordingEntryPageFixture(Number(new URL(url, "https://local.test").searchParams.get("offset")))));
        const view = setup();
        view.client.setQueryData(queryKeys.recordings.detail(recordingEntryID), "metadata");
        view.client.setQueryData(queryKeys.recordings.detail(recordingEntryID, true), "legacy preview");
        try {
            await waitFor(() => expect(view.result.current.isSuccess).toBe(true));
            for (const offset of [20, 40, 20, 0]) {
                view.rerender({ id: recordingEntryID, offset });
                await waitFor(() => expect(view.result.current.data?.offset).toBe(offset));
                await waitFor(() => expect(entryQueries(view.client)).toHaveLength(1));
                expect(entryQueries(view.client)[0]!.state.data).toEqual(recordingEntryPageFixture(offset));
            }
            expect(fetcher).toHaveBeenCalledTimes(5);
            expect(view.client.getQueryData(queryKeys.recordings.detail(recordingEntryID))).toBe("metadata");
            expect(view.client.getQueryData(queryKeys.recordings.detail(recordingEntryID, true))).toBe("legacy preview");
            view.unmount();
            await waitFor(() => expect(entryQueries(view.client)).toHaveLength(0));
        } finally { view.unmount(); view.client.clear(); }
    });

    it("aborts a previous page and ignores a late response when the cursor changes", async () => {
        let finish!: (value: Response) => void;
        fetcher.mockImplementation(async (url: string) => url.includes("offset=0&") ? new Promise<Response>(resolve => { finish = resolve; }) : reply(recordingEntryPageFixture(20)));
        const view = setup();
        try {
            await waitFor(() => expect(fetcher).toHaveBeenCalledOnce());
            const signal = fetcher.mock.calls[0]![1].signal as AbortSignal;
            view.rerender({ id: recordingEntryID, offset: 20 });
            await waitFor(() => expect(view.result.current.data?.offset).toBe(20));
            expect(signal.aborted).toBe(true);
            await act(async () => { finish(reply(recordingEntryPageFixture())); });
            expect(view.result.current.data?.offset).toBe(20);
            await waitFor(() => expect(entryQueries(view.client)).toHaveLength(1));
            expect(view.client.getQueryData(queryKeys.recordings.entries(recordingEntryID, 0))).toBeUndefined();
        } finally { view.unmount(); view.client.clear(); }
    });

    it.each(["unmount", "identity"])("cancels a pending read on %s without turning cancellation into an API error", async reason => {
        fetcher.mockImplementation((_url: string, init: RequestInit) => new Promise((_resolve, reject) => init.signal!.addEventListener("abort", () => reject(new DOMException("Aborted", "AbortError")))));
        const view = setup();
        try {
            await waitFor(() => expect(fetcher).toHaveBeenCalledOnce());
            const signal = fetcher.mock.calls[0]![1].signal as AbortSignal;
            if (reason === "unmount") view.unmount();
            else view.rerender({ id: "another-recording", offset: 0 });
            await waitFor(() => expect(signal.aborted).toBe(true));
            await waitFor(() => expect(view.client.getQueryState(queryKeys.recordings.entries(recordingEntryID, 0))).toBeUndefined());
            if (reason === "identity") expect(fetcher.mock.calls[1]![0]).toContain("/another-recording/entries?");
        } finally { view.unmount(); view.client.clear(); }
    });

    it("shares a pending page until its last observer leaves", async () => {
        fetcher.mockImplementation((_url: string, init: RequestInit) => new Promise((_resolve, reject) => init.signal!.addEventListener("abort", () => reject(new DOMException("Aborted", "AbortError")))));
        const view = setup();
        const wrapper = ({ children }: { children: React.ReactNode }) => <QueryClientProvider client={view.client}>{children}</QueryClientProvider>;
        const other = renderHook(() => useRecordingEntries(recordingEntryID), { wrapper });
        try {
            await waitFor(() => expect(fetcher).toHaveBeenCalledOnce());
            const signal = fetcher.mock.calls[0]![1].signal as AbortSignal;
            view.unmount(); expect(signal.aborted).toBe(false);
            other.unmount(); await waitFor(() => expect(signal.aborted).toBe(true));
        } finally { view.unmount(); other.unmount(); view.client.clear(); }
    });

    it("does not fetch without a recording identity or automatically retry a rejected page", async () => {
        fetcher.mockResolvedValue(reply({ ...recordingEntryPageFixture(), recording_id: "wrong-recording" }));
        const view = setup({ id: "", offset: 0 });
        try {
            expect(fetcher).not.toHaveBeenCalled();
            view.rerender({ id: recordingEntryID, offset: 0 });
            await waitFor(() => expect(view.result.current.isError).toBe(true));
            expect(view.result.current.data).toBeUndefined();
            expect(fetcher).toHaveBeenCalledOnce();
        } finally { view.unmount(); view.client.clear(); }
    });
});
