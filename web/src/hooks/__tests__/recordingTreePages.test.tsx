import { act, renderHook, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider, type InfiniteData } from "@tanstack/react-query";
import { beforeEach, afterEach, describe, expect, it, vi } from "vitest";
import { queryKeys, useRecordingsTree } from "../queries";
import { recordingTreePages, treeOriginFixture } from "@/test/recording-tree-fixtures";
import type { RecordingTreePageView } from "@/types/api";

const fetcher = vi.fn();
const reply = (body: unknown) => new Response(JSON.stringify(body));
beforeEach(() => { fetcher.mockReset(); vi.stubGlobal("fetch", fetcher); });
afterEach(() => vi.unstubAllGlobals());
const createClient = () => new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: Infinity } } });

describe("endpoint page cache", () => {
    it("separates paged data from the legacy tree and deduplicates rapid requests for the same next page", async () => {
        const client = createClient(); client.setQueryData(queryKeys.recordings.tree, ["legacy cache"]);
        let finish!: (value: Response) => void;
        fetcher.mockImplementation(async (url: string) => url.endsWith("offset=0") ? reply(recordingTreePages[0]) : new Promise<Response>(resolve => { finish = resolve; }));
        const wrapper = ({ children }: { children: React.ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>;
        const { result, unmount } = renderHook(() => useRecordingsTree(), { wrapper });
        try {
            await waitFor(() => expect(result.current.isSuccess).toBe(true)); expect(fetcher).toHaveBeenCalledOnce();
            let first!: Promise<unknown>, second!: Promise<unknown>;
            act(() => { first = result.current.fetchNextPage({ cancelRefetch: false }); second = result.current.fetchNextPage({ cancelRefetch: false }); });
            await waitFor(() => expect(fetcher).toHaveBeenCalledTimes(2));
            await act(async () => { finish(reply(recordingTreePages[1])); await Promise.all([first, second]); });
            await waitFor(() => expect(result.current.pagesLoaded).toBe(2));
            expect(fetcher).toHaveBeenCalledTimes(2);
            expect(result.current.data![0]!.recording_count).toBe(9);
            expect(client.getQueryData<InfiniteData<RecordingTreePageView>>(queryKeys.recordings.treePages())?.pageParams).toEqual([0, 50]);
            expect(client.getQueryData(queryKeys.recordings.tree)).toEqual(["legacy cache"]);
        } finally { unmount(); client.clear(); }
    });
    it("refreshes only already loaded pages on invalidation and replaces counts without adding them again", async () => {
        const client = createClient(); let changed = false;
        fetcher.mockImplementation(async (url: string) => {
            if (!url.endsWith("offset=0")) return reply(recordingTreePages[1]);
            const original = recordingTreePages[0]!;
            return reply(changed ? { ...original, items: [{ ...original.items[0], recording_count: 5, paths: [{ ...original.items[0]!.paths[0], recording_count: 2 }, original.items[0]!.paths[1]] }] } : original);
        });
        const wrapper = ({ children }: { children: React.ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>;
        const { result, unmount } = renderHook(() => useRecordingsTree(), { wrapper });
        try {
            await waitFor(() => expect(result.current.isSuccess).toBe(true));
            await act(async () => { await result.current.fetchNextPage({ cancelRefetch: false }); });
            await waitFor(() => expect(result.current.pagesLoaded).toBe(2));
            expect(result.current.data![0]!.recording_count).toBe(9);
            changed = true; await act(async () => { await client.invalidateQueries({ queryKey: queryKeys.recordings.all }); });
            await waitFor(() => expect(result.current.data![0]!.recording_count).toBe(10));
            const origin = result.current.data!.find(row => row.origin === treeOriginFixture.origin)!;
            expect(origin.recording_count).toBe(10); expect(origin.paths[0]!.recording_count).toBe(2);
            expect(result.current.pagesLoaded).toBe(2); expect(result.current.hasNextPage).toBe(true);
            expect(fetcher.mock.calls.map(([url]) => new URL(url, "https://local.test").searchParams.get("offset"))).toEqual(["0", "50", "0", "50"]);
        } finally { unmount(); client.clear(); }
    });
});
