import { act, renderHook, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { useCampaignStream } from "../useSSE";
import { queryKeys, useCampaign, useCampaignStats } from "../queries";
import type { Campaign, CampaignStats } from "@/types/api";
import { campaignFixture, statsFixture } from "@/test/api-fixtures";
import { visualizationFixture } from "@/test/visualization-fixtures";
import { enableNotifications, resetNotifications, useNotificationState } from "@/utils/notifications";

const id = campaignFixture.id;
const runA = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", runB = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb";
const detailKey = queryKeys.campaigns.detail(id), statsKey = queryKeys.campaigns.stats(id), visualKey = queryKeys.campaigns.visualization(id);
const campaign = (runId?: string, status: Campaign["status"] = "RUNNING") => ({ ...campaignFixture, active_run_id: runId, status });
const stats = (runId?: string, changes: Partial<CampaignStats> = {}): CampaignStats => ({ ...statsFixture, run_id: runId, ...changes });
type Source = { onopen: (() => void) | null; onmessage: ((event: MessageEvent) => void) | null; onerror: (() => void) | null; close: ReturnType<typeof vi.fn>; addEventListener: ReturnType<typeof vi.fn> };
let client: QueryClient, sources: Source[];
const source = () => sources[sources.length - 1]!;
const frame = (value: unknown) => new MessageEvent("message", { data: JSON.stringify(value) });
const done = (stream: Source, value: unknown) => stream.addEventListener.mock.calls.find(([type]) => type === "done")![1](frame(value));
const wrapper = ({ children }: { children: React.ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>;
beforeEach(() => {
    client = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: Infinity }, mutations: { retry: false } } }); sources = [];
    client.setQueryData(detailKey, campaign(runA)); resetNotifications();
    vi.spyOn(globalThis, "EventSource").mockImplementation(function () {
        const stream: Source = { onopen: null, onmessage: null, onerror: null, close: vi.fn(), addEventListener: vi.fn() }; sources.push(stream); return stream as unknown as EventSource;
    });
});
afterEach(() => { client.clear(); resetNotifications(); vi.restoreAllMocks(); vi.unstubAllGlobals(); vi.useRealTimers(); });

describe("campaign SSE run identity", () => {
    it.each(["message", "done"] as const)("ignores a delayed FINISHED A %s after RUNNING B is known, including before React rerenders", async event => {
        vi.stubGlobal("Notification", undefined); await enableNotifications();
        const { result } = renderHook(() => ({ stream: useCampaignStream(id, true), notices: useNotificationState() }), { wrapper });
        act(() => source().onmessage?.(frame(stats(runA, { notifications: { critical_count: 1 } }))));
        const old = source(); const currentStats = stats(runB, { tests_total: 99, notifications: { critical_count: 1 } });
        const visual = { campaign_id: id, status: "RUNNING", visualization: visualizationFixture({ tests_total: 99 }) };
        act(() => {
            client.setQueryData(detailKey, campaign(runB)); client.setQueryData(statsKey, currentStats); client.setQueryData(visualKey, visual);
            if (event === "done") done(old, stats(runA, { status: "FINISHED", notifications: { critical_count: 100 } }));
            else old.onmessage?.(frame(stats(runA, { status: "FINISHED", notifications: { critical_count: 100 } })));
        });
        expect(client.getQueryData(detailKey)).toMatchObject({ active_run_id: runB, status: "RUNNING" });
        expect(client.getQueryData(statsKey)).toEqual(currentStats); expect(client.getQueryData(visualKey)).toEqual(visual);
        expect(result.current.notices.notices).toHaveLength(0);
        await waitFor(() => expect(sources).toHaveLength(2));
        act(() => { source().onopen?.(); source().onmessage?.(frame(currentStats)); });
        expect(result.current.stream.connectionState).toBe("live");
        expect(client.getQueryData(detailKey)).toMatchObject({ status: "RUNNING" });
    });
    it("reopens the same enabled campaign when its known run changes after completion", async () => {
        const { result } = renderHook(() => useCampaignStream(id, true), { wrapper });
        act(() => { source().onopen?.(); source().onmessage?.(frame(stats(runA, { status: "FINISHED" }))); });
        expect(result.current.connectionState).toBe("complete");
        act(() => client.setQueryData(detailKey, campaign(runB)));
        await waitFor(() => expect(sources).toHaveLength(2));
        act(() => { source().onopen?.(); source().onmessage?.(frame(stats(runB))); });
        expect(result.current.connectionState).toBe("live"); expect(client.getQueryData(statsKey)).toMatchObject({ run_id: runB });
        act(() => done(source(), stats(runB, { status: "STOPPED" })));
        expect(result.current.connectionState).toBe("complete");
    });
    it("does not close or complete a current stream for another run's valid done frame", () => {
        client.setQueryData(detailKey, campaign(runB));
        const { result } = renderHook(() => useCampaignStream(id, true), { wrapper });
        act(() => { source().onopen?.(); source().onmessage?.(frame(stats(runB))); });
        const stream = source(); act(() => done(stream, stats(runA, { status: "FINISHED" })));
        expect(stream.close).not.toHaveBeenCalled(); expect(result.current.connectionState).toBe("live");
        expect(client.getQueryData(statsKey)).toMatchObject({ run_id: runB, status: "RUNNING" });
    });
    it.each([runA, undefined])("confirms a new run from another client before accepting its frames (previous run %s)", async previousRun => {
        client.setQueryData(detailKey, campaign(previousRun));
        let server = campaign(previousRun);
        const fetcher = vi.fn(async (_url: string, _init: RequestInit) => new Response(JSON.stringify(server))); vi.stubGlobal("fetch", fetcher);
        const { result } = renderHook(() => { useCampaign(id); return useCampaignStream(id, true); }, { wrapper });
        await waitFor(() => expect(fetcher).toHaveBeenCalledOnce());
        server = campaign(runB);
        act(() => source().onmessage?.(frame(stats(runB, { tests_total: 8 }))));
        expect(client.getQueryData(statsKey)).toBeUndefined();
        await waitFor(() => expect(client.getQueryData<Campaign>(detailKey)?.active_run_id).toBe(runB));
        await waitFor(() => expect(sources).toHaveLength(2));
        act(() => { source().onopen?.(); source().onmessage?.(frame(stats(runB, { tests_total: 8 }))); });
        expect(client.getQueryData(statsKey)).toMatchObject({ run_id: runB, tests_total: 8 }); expect(result.current.connectionState).toBe("live");
        expect(fetcher.mock.calls.every(([, init]) => (init as RequestInit).method === "GET")).toBe(true);
    });
    it("cancels previous-run HTTP reads for details, statistics and visualization before their late results arrive", async () => {
        const signals: AbortSignal[] = [], finish: (() => void)[] = [];
        const { result } = renderHook(() => useCampaignStream(id, true), { wrapper });
        const reads = [detailKey, statsKey, visualKey].map(queryKey => client.fetchQuery({ queryKey, queryFn: ({ signal }) => {
            signals.push(signal); return new Promise(resolve => finish.push(() => resolve(queryKey === detailKey ? campaign(runA, "FINISHED") : stats(runA, { status: "FINISHED" }))));
        } }).catch(() => undefined));
        act(() => client.setQueryData(detailKey, campaign(runB)));
        await waitFor(() => expect(signals.every(signal => signal.aborted)).toBe(true));
        act(() => { source().onopen?.(); source().onmessage?.(frame(stats(runB, { tests_total: 17, execution: { visualization: visualizationFixture({ tests_total: 17 }) } }))); });
        await act(async () => { finish.forEach(resolve => resolve()); await Promise.all(reads); });
        expect(client.getQueryData(detailKey)).toMatchObject({ active_run_id: runB, status: "RUNNING" });
        expect(client.getQueryData(statsKey)).toMatchObject({ run_id: runB, tests_total: 17 }); expect(client.getQueryData(visualKey)).toMatchObject({ visualization: { tests_total: 17 } });
        expect(result.current.connectionState).toBe("live");
    });
    it("keeps run identity when reconnecting and rejects a previous-run completion on the recovered stream", async () => {
        vi.useFakeTimers(); vi.spyOn(Math, "random").mockReturnValue(0); client.setQueryData(detailKey, campaign(runB));
        const { result } = renderHook(() => useCampaignStream(id, true), { wrapper });
        act(() => { source().onopen?.(); source().onerror?.(); });
        expect(result.current.connectionState).toBe("waiting");
        await act(async () => { await vi.advanceTimersByTimeAsync(1000); });
        const recovered = source(); act(() => { recovered.onopen?.(); done(recovered, stats(runA, { status: "FINISHED" })); });
        expect(result.current.connectionState).toBe("live"); expect(recovered.close).not.toHaveBeenCalled();
        act(() => recovered.onmessage?.(frame(stats(runB)))); expect(client.getQueryData(statsKey)).toMatchObject({ run_id: runB });
    });
    it.each(["message", "done"] as const)("does not attach a legacy %s frame to an already known modern run", event => {
        client.setQueryData(detailKey, campaign(runB));
        const { result } = renderHook(() => useCampaignStream(id, true), { wrapper }); act(() => source().onopen?.());
        act(() => { if (event === "done") done(source(), stats(undefined, { status: "FINISHED" })); else source().onmessage?.(frame(stats(undefined, { status: "FINISHED" }))); });
        expect(client.getQueryData(statsKey)).toBeUndefined(); expect(result.current.connectionState).toBe("live"); expect(source().close).not.toHaveBeenCalled();
    });
    it("keeps a legacy campaign without run metadata observable through completion", () => {
        client.setQueryData(detailKey, campaign(undefined));
        const { result } = renderHook(() => useCampaignStream(id, true), { wrapper });
        act(() => { source().onopen?.(); source().onmessage?.(frame(stats(undefined))); done(source(), stats(undefined, { status: "FINISHED" })); });
        expect(client.getQueryData(detailKey)).toMatchObject({ status: "FINISHED" }); expect(client.getQueryData(statsKey)).toMatchObject({ status: "FINISHED" });
        expect(result.current.connectionState).toBe("complete");
    });
});

describe("REST statistics fallback run identity", () => {
    it.each([runA, undefined])("discovers an external restart through fallback polling after a terminal run (%s)", async previousRun => {
        let server = campaign(previousRun, "FINISHED"); client.setQueryData(detailKey, server);
        const fetcher = vi.fn(async (url: string, _init: RequestInit) => new Response(JSON.stringify(url.endsWith("/stats") ? stats(server.active_run_id, { status: server.status }) : server)));
        vi.stubGlobal("fetch", fetcher);
        const { result } = renderHook(() => { useCampaign(id); return useCampaignStats(id, false, false); }, { wrapper });
        await waitFor(() => expect(client.getQueryState(detailKey)?.fetchStatus).toBe("idle"));
        server = campaign(runB);
        await act(async () => { await result.current.refetch(); });
        await waitFor(() => expect(result.current.data?.run_id).toBe(runB));
        expect(client.getQueryData(detailKey)).toMatchObject({ active_run_id: runB, status: "RUNNING" });
        expect(fetcher.mock.calls.every(([, init]) => init.method === "GET")).toBe(true);
    });
    it("hides the previous cached snapshot and exposes matching current-run statistics", async () => {
        client.setQueryData(detailKey, campaign(runB)); client.setQueryData(statsKey, stats(runA));
        const { result } = renderHook(() => useCampaignStats(id, false, false), { wrapper }); expect(result.current.data).toBeUndefined();
        act(() => client.setQueryData(statsKey, stats(runB)));
        await waitFor(() => expect(result.current.data?.run_id).toBe(runB));
    });
    it("rejects an HTTP response for the previous run even when it finishes after the current run becomes known", async () => {
        let finish!: (response: Response) => void;
        vi.stubGlobal("fetch", vi.fn(() => new Promise<Response>(resolve => { finish = resolve; })));
        const { result } = renderHook(() => useCampaignStats(id, true, false), { wrapper });
        act(() => client.setQueryData(detailKey, campaign(runB)));
        await act(async () => finish(new Response(JSON.stringify(stats(runA, { status: "FINISHED" })))));
        await waitFor(() => expect(result.current.error).toBeTruthy()); expect(result.current.data).toBeUndefined();
        expect(client.getQueryData(statsKey)).toBeUndefined(); expect(client.getQueryData(detailKey)).toMatchObject({ active_run_id: runB, status: "RUNNING" });
    });
    it("reads legacy statistics when no run identity exists", async () => {
        client.setQueryData(detailKey, campaign(undefined)); vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify(stats(undefined)))));
        const { result } = renderHook(() => useCampaignStats(id, true, false), { wrapper }); await waitFor(() => expect(result.current.data?.status).toBe("RUNNING"));
    });
});
