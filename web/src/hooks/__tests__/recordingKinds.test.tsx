import { act, renderHook } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { queryKeys, useSetRecordingKind } from "../queries";
import { recordingFixture } from "@/test/api-fixtures";
import { getRecording } from "@/api/recordings";
import type { RecordingSession } from "@/types/api";

const fetcher = vi.fn();
const recording: RecordingSession = { ...recordingFixture, kind: "unclassified", source: "legacy", entry_count: 1 };
beforeEach(() => { fetcher.mockReset(); vi.stubGlobal("fetch", fetcher); });
afterEach(() => vi.unstubAllGlobals());
const createClient = () => new QueryClient({ defaultOptions: { queries: { gcTime: Infinity }, mutations: { retry: false } } });

describe("recording classification cache", () => {
    it("merges metadata into both detail variants, retains entries and invalidates lists and paged seed choices", async () => {
        const client = createClient();
        const { entries, ...metadata } = recording;
        client.setQueryData(queryKeys.recordings.detail(recording.id, true), recording);
        client.setQueryData(queryKeys.recordings.detail(recording.id), metadata);
        const choices = [queryKeys.recordings.list({ offset: 0 }), ["recordings", "choices"], queryKeys.recordings.tree, queryKeys.recordings.treePages()];
        for (const key of choices) client.setQueryData(key, { existing: true });
        fetcher.mockResolvedValue(new Response(JSON.stringify({ ...metadata, kind: "scenario" })));
        const wrapper = ({ children }: { children: React.ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>;
        const { result, unmount } = renderHook(() => useSetRecordingKind(), { wrapper });
        try {
            await act(async () => { await result.current.mutateAsync({ id: recording.id, kind: "scenario" }); });
            const detail = client.getQueryData<RecordingSession>(queryKeys.recordings.detail(recording.id, true));
            expect(detail).toMatchObject({ kind: "scenario", source: "legacy", entries });
            expect(detail?.entries).toBe(recording.entries);
            expect(client.getQueryData(queryKeys.recordings.detail(recording.id))).toEqual({ ...metadata, kind: "scenario" });
            for (const key of choices) expect(client.getQueryState(key)?.isInvalidated).toBe(true);
            expect(fetcher).toHaveBeenCalledOnce();
        } finally { unmount(); client.clear(); }
    });
    it("leaves cached purpose, source and bodies untouched on an invalid server response", async () => {
        const client = createClient();
        client.setQueryData(queryKeys.recordings.detail(recording.id, true), recording);
        const invalidate = vi.spyOn(client, "invalidateQueries");
        fetcher.mockResolvedValue(new Response('{"kind":"scenario"}'));
        const wrapper = ({ children }: { children: React.ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>;
        const { result, unmount } = renderHook(() => useSetRecordingKind(), { wrapper });
        try {
            await act(async () => { await expect(result.current.mutateAsync({ id: recording.id, kind: "scenario" })).rejects.toThrow(); });
            expect(client.getQueryData(queryKeys.recordings.detail(recording.id, true))).toBe(recording);
            expect(invalidate).not.toHaveBeenCalled(); expect(fetcher).toHaveBeenCalledOnce();
        } finally { unmount(); client.clear(); }
    });
    it("cancels an older detail read before saving so it cannot restore unclassified metadata", async () => {
        const client = createClient();
        const key = queryKeys.recordings.detail(recording.id, true);
        client.setQueryData(key, recording);
        let readSignal: AbortSignal | undefined;
        fetcher.mockImplementation(async (_url: string, init: RequestInit) => {
            if (init.method === "PATCH") return new Response(JSON.stringify({ ...recording, kind: "independent", entries: undefined }));
            readSignal = init.signal ?? undefined;
            return new Promise<Response>((_resolve, reject) => readSignal!.addEventListener("abort", () => reject(new DOMException("Canceled", "AbortError")), { once: true }));
        });
        const staleRead = client.fetchQuery({ queryKey: key, queryFn: ({ signal }) => getRecording(recording.id, true, 65536, signal) }).catch(() => undefined);
        const wrapper = ({ children }: { children: React.ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>;
        const { result, unmount } = renderHook(() => useSetRecordingKind(), { wrapper });
        try {
            await act(async () => { await result.current.mutateAsync({ id: recording.id, kind: "independent" }); });
            await staleRead;
            expect(readSignal?.aborted).toBe(true);
            expect(client.getQueryData(key)).toMatchObject({ kind: "independent", source: "legacy", entries: recording.entries });
        } finally { unmount(); client.clear(); }
    });
});
