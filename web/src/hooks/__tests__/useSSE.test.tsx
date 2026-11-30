import { campaignRunKeys } from "@/hooks/campaignRuns";
import { describe, it, expect, vi, beforeEach, afterEach } from "vitest";
import { renderHook, act } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { totalFindings, useCampaignStream } from "@/hooks/useSSE";
import { mlStats } from "@/test/ml-fixtures";
import { queryKeys } from "@/hooks/queries";
import type { CampaignStats } from "@/types/api";
import { visualizationFixture } from "@/test/visualization-fixtures";
import { requireAPIToken, setAPIToken } from "@/api/access";

let queryClient: QueryClient;
let mockEventSource: { url: string; onopen: (() => void) | null; onmessage: ((e: MessageEvent) => void) | null; onerror: (() => void) | null; close: ReturnType<typeof vi.fn>; addEventListener: ReturnType<typeof vi.fn> };

const wrapper = ({ children }: { children: React.ReactNode }) => (
    <QueryClientProvider client={queryClient}>
        {children}
    </QueryClientProvider>
);

const makeStats = (overrides: Partial<CampaignStats> = {}): CampaignStats => ({
    campaign_id: "c1",
    status: "RUNNING",
    tests_total: 100,
    tests_per_sec: 10,
    timeouts: 1,
    server_errors: 2,
    latency_regressions: 3,
    regex_matches: 4,
    last_activity_at: new Date().toISOString(),
    recording_selection: { available: true, selected: 5, found: 5, exchanges: 50 },
    ...overrides,
});

beforeEach(() => {
    queryClient = new QueryClient({
        defaultOptions: { queries: { retry: false, gcTime: 0, staleTime: 0 }, mutations: { retry: false } },
    });

    // Reset the mock EventSource constructor
    vi.spyOn(globalThis, "EventSource").mockImplementation(function (url: any) {
        mockEventSource = {
            url: url as string,
            onopen: null,
            onmessage: null,
            onerror: null,
            close: vi.fn(),
            addEventListener: vi.fn(),
        };
        return mockEventSource as unknown as EventSource;
    });
});

afterEach(() => {
    setAPIToken("");
    vi.useRealTimers();
    vi.restoreAllMocks();
});

// Recovery must survive prolonged outages without replaying server commands.
describe("campaign stream recovery", () => {
    beforeEach(() => { vi.useFakeTimers(); vi.spyOn(Math, "random").mockReturnValue(0); });

    it("retries beyond three failures with bounded exponential jitter, including short handshakes", () => {
        const constructor = vi.mocked(globalThis.EventSource);
        const { result } = renderHook(() => useCampaignStream("c1", true), { wrapper });
        for (let index = 0; index < 10; index++) {
            act(() => { mockEventSource.onopen?.(); mockEventSource.onmessage?.(new MessageEvent("message", { data: JSON.stringify(makeStats()) })); mockEventSource.onerror?.(); });
            const delay = result.current.retryAt! - Date.now();
            expect(delay).toBe(Math.min(15000, 1000 * 2 ** index));
            const attempts = constructor.mock.calls.length;
            act(() => vi.advanceTimersByTime(delay - 1));
            expect(constructor).toHaveBeenCalledTimes(attempts);
            act(() => vi.advanceTimersByTime(1));
            expect(constructor).toHaveBeenCalledTimes(attempts + 1);
        }
        expect(result.current.connectionState).toBe("connecting");
    });

    it("applies growing backoff even when constructing the stream throws", () => {
        vi.mocked(globalThis.EventSource).mockImplementation(() => { throw new Error("Unavailable"); });
        vi.mocked(Math.random).mockReturnValue(1);
        const { result } = renderHook(() => useCampaignStream("c1", true), { wrapper });
        for (const delay of [2000, 4000, 8000, 16000, 30000, 30000]) {
            expect(result.current.retryAt! - Date.now()).toBe(delay);
            act(() => vi.advanceTimersByTime(delay));
        }
    });

    it("resets backoff only after sustained valid traffic", () => {
        const { result } = renderHook(() => useCampaignStream("c1", true), { wrapper });
        for (const delay of [1000, 2000, 4000]) {
            act(() => mockEventSource.onerror?.());
            act(() => vi.advanceTimersByTime(delay));
        }
        act(() => mockEventSource.onmessage?.(new MessageEvent("message", { data: JSON.stringify(makeStats()) })));
        act(() => vi.advanceTimersByTime(10000));
        act(() => mockEventSource.onerror?.());
        expect(result.current.retryAt! - Date.now()).toBe(1000);
    });

    it("keeps terminal detail when an older running detail read resolves", async () => {
        const key = queryKeys.campaigns.detail("c1");
        queryClient.setQueryData(key, { id: "c1", status: "RUNNING", name: "Campaign" });
        let resolve!: (value: unknown) => void;
        const read = queryClient.fetchQuery({ queryKey: key, queryFn: () => new Promise(value => { resolve = value; }) }).catch(() => undefined);
        const { result } = renderHook(() => useCampaignStream("c1", true), { wrapper });
        act(() => mockEventSource.onmessage?.(new MessageEvent("message", { data: JSON.stringify(makeStats({ status: "STOPPED" })) })));
        await act(async () => { resolve({ id: "c1", status: "RUNNING" }); await read; });
        expect(queryClient.getQueryData(key)).toMatchObject({ status: "STOPPED", name: "Campaign" });
        act(() => { result.current.retry(); vi.advanceTimersByTime(120000); });
        expect(globalThis.EventSource).toHaveBeenCalledOnce();
    });

    it("recovers a silent stream, rate-limits repeated Retry and cancels old timers on campaign change", () => {
        const { result, rerender, unmount } = renderHook(({ id }) => useCampaignStream(id, true), { initialProps: { id: "c1" }, wrapper });
        const old = mockEventSource;
        act(() => vi.advanceTimersByTime(15000));
        expect(result.current.connectionState).toBe("waiting");
        expect(old.close).toHaveBeenCalledOnce();
        act(() => { for (let i = 0; i < 20; i++) result.current.retry(); vi.advanceTimersByTime(0); });
        expect(globalThis.EventSource).toHaveBeenCalledTimes(2);
        act(() => { mockEventSource.onerror?.(); for (let i = 0; i < 20; i++) result.current.retry(); vi.advanceTimersByTime(999); });
        expect(globalThis.EventSource).toHaveBeenCalledTimes(2);
        rerender({ id: "c2" });
        const current = mockEventSource;
        act(() => { old.onmessage?.(new MessageEvent("message", { data: JSON.stringify(makeStats({ status: "FINISHED" })) })); vi.advanceTimersByTime(1); });
        expect(globalThis.EventSource).toHaveBeenCalledTimes(3);
        expect(queryClient.getQueryData(queryKeys.campaigns.stats("c1"))).toBeUndefined();
        unmount(); expect(current.close).toHaveBeenCalledOnce();
        act(() => vi.advanceTimersByTime(120000));
        expect(globalThis.EventSource).toHaveBeenCalledTimes(3);
    });

    it.each(["FINISHED", "STOPPED", "FAILED"] as const)("latches %s across late errors, token changes and online recovery", status => {
        const { result } = renderHook(() => useCampaignStream("c1", true), { wrapper });
        const source = mockEventSource;
        const done = source.addEventListener.mock.calls.find(call => call[0] === "done")![1] as (event: MessageEvent) => void;
        act(() => done(new MessageEvent("done", { data: JSON.stringify(makeStats({ status })) })));
        expect(result.current.connectionState).toBe("complete");
        act(() => { source.onerror?.(); result.current.retry(); setAPIToken("new-token"); window.dispatchEvent(new Event("online")); vi.advanceTimersByTime(120000); });
        expect(result.current.connectionState).toBe("complete");
        expect(globalThis.EventSource).toHaveBeenCalledOnce();
    });

    it("retries malformed completion frames and permits a server-confirmed new run", () => {
        const { result, rerender } = renderHook(({ enabled }) => useCampaignStream("c1", enabled), { initialProps: { enabled: true }, wrapper });
        const done = mockEventSource.addEventListener.mock.calls.find(call => call[0] === "done")![1] as (event: MessageEvent) => void;
        act(() => done(new MessageEvent("done", { data: "{}" })));
        expect(result.current.connectionState).toBe("waiting");
        act(() => vi.advanceTimersByTime(1000));
        act(() => mockEventSource.onmessage?.(new MessageEvent("message", { data: JSON.stringify(makeStats({ status: "FINISHED" })) })));
        rerender({ enabled: false }); rerender({ enabled: true });
        expect(result.current.connectionState).toBe("connecting");
        expect(globalThis.EventSource).toHaveBeenCalledTimes(3);
    });

    it("pauses while offline or access is required, and resumes when available", () => {
        let online = false;
        vi.spyOn(navigator, "onLine", "get").mockImplementation(() => online);
        const { result } = renderHook(() => useCampaignStream("c1", true), { wrapper });
        expect(result.current.connectionState).toBe("offline");
        act(() => { result.current.retry(); vi.advanceTimersByTime(60000); });
        expect(globalThis.EventSource).not.toHaveBeenCalled();
        act(() => { online = true; window.dispatchEvent(new Event("online")); vi.advanceTimersByTime(0); });
        expect(globalThis.EventSource).toHaveBeenCalledOnce();
        const current = mockEventSource;
        act(() => requireAPIToken());
        expect(current.close).toHaveBeenCalledOnce();
        expect(result.current.connectionState).toBe("auth-required");
        act(() => { result.current.retry(); vi.advanceTimersByTime(60000); });
        expect(globalThis.EventSource).toHaveBeenCalledOnce();
        // Clearing access requirements allows the ordinary native stream to resume.
        act(() => setAPIToken(""));
        expect(globalThis.EventSource).toHaveBeenCalledTimes(2);
    });
});

// Initialization

describe("useCampaignStream", () => {
    it("counts durable ML findings without substituting operational anomaly evaluations", () => {
        expect(totalFindings(makeStats({ isolation_forest_anomalies: 2, embedding_anomalies: 3, execution: { ml: { ...mlStats, isolation_forest: { ...mlStats.isolation_forest, anomalies: 900 } } } }))).toBe(15);
        expect(totalFindings(makeStats())).toBe(10);
        const invalidate = vi.spyOn(queryClient, "invalidateQueries"); renderHook(() => useCampaignStream("c1", true), { wrapper });
        act(() => mockEventSource.onmessage?.(new MessageEvent("message", { data: JSON.stringify(makeStats()) }))); invalidate.mockClear();
        const snapshot = makeStats({ isolation_forest_anomalies: 1, embedding_anomalies: 1, execution: { ml: mlStats } });
        act(() => mockEventSource.onmessage?.(new MessageEvent("message", { data: JSON.stringify(snapshot) })));
        expect(queryClient.getQueryData(queryKeys.campaigns.stats("c1"))).toEqual(snapshot); expect(invalidate).toHaveBeenCalledWith({ queryKey: ["campaigns", "findings", "c1"] });
    });
    it("does not create EventSource when enabled=false", () => {
        const constructorSpy = vi.spyOn(globalThis, "EventSource");

        renderHook(() => useCampaignStream("c1", false), { wrapper });

        expect(constructorSpy).not.toHaveBeenCalled();
    });

    it("creates EventSource with correct URL when enabled", () => {
        renderHook(() => useCampaignStream("c1", true), { wrapper });

        expect(mockEventSource.url).toBe("/api/v1/campaigns/c1/stream");
    });

    it("does not create EventSource when campaignId is empty", () => {
        const constructorSpy = vi.spyOn(globalThis, "EventSource");

        renderHook(() => useCampaignStream("", true), { wrapper });

        expect(constructorSpy).not.toHaveBeenCalled();
    });

    // Connection state

    it("sets isConnected=true on open", () => {
        const { result } = renderHook(() => useCampaignStream("c1", true), { wrapper });

        expect(result.current.isConnected).toBe(false);

        act(() => {
            mockEventSource.onopen?.();
        });

        expect(result.current.isConnected).toBe(true);
    });

    // Message handling

    it("updates stats cache on valid message", () => {
        const stats = makeStats();
        const setSpy = vi.spyOn(queryClient, "setQueryData");

        renderHook(() => useCampaignStream("c1", true), { wrapper });

        act(() => {
            mockEventSource.onmessage?.(new MessageEvent("message", { data: JSON.stringify(stats) }));
        });

        expect(setSpy).toHaveBeenCalledWith(queryKeys.campaigns.stats("c1"), stats);
    });

    it("replaces persisted visualization snapshots and invalidates timeline from the unique finding count", () => {
        const invalidate = vi.spyOn(queryClient, "invalidateQueries");
        renderHook(() => useCampaignStream("c1", true), { wrapper });
        const visual = visualizationFixture();
        act(() => mockEventSource.onmessage?.(new MessageEvent("message", { data: JSON.stringify(makeStats({ execution: { visualization: visual } })) })));
        expect(queryClient.getQueryData(queryKeys.campaigns.visualization("c1"))).toEqual({ campaign_id: "c1", status: "RUNNING", visualization: visual });
        invalidate.mockClear();
        const next = { ...visual, findings_total: 2, tests_total: 20 };
        act(() => mockEventSource.onmessage?.(new MessageEvent("message", { data: JSON.stringify(makeStats({ execution: { visualization: next } })) })));
        expect(queryClient.getQueryData(queryKeys.campaigns.visualization("c1"))).toEqual({ campaign_id: "c1", status: "RUNNING", visualization: next });
        expect(invalidate).toHaveBeenCalledWith({ queryKey: ["campaigns", "timeline", "c1"] });
        expect(sessionStorage.length).toBe(0); expect(localStorage.length).toBe(0);
    });

    it("clears the previous run's measurements when SSE reports unavailable history", () => {
        const visual = visualizationFixture();
        queryClient.setQueryData(queryKeys.campaigns.visualization("c1"), { campaign_id: "c1", status: "FINISHED", visualization: visual });
        renderHook(() => useCampaignStream("c1", true), { wrapper });
        const unavailable = { ...visual, available: false, points: null, endpoints: null };
        act(() => mockEventSource.onmessage?.(new MessageEvent("message", { data: JSON.stringify(makeStats({ execution: { visualization: unavailable } })) })));
        expect(queryClient.getQueryData(queryKeys.campaigns.visualization("c1"))).toMatchObject({ visualization: { available: false, points: null } });
    });

    it("prevents a slower REST response from replacing a newer SSE snapshot", async () => {
        let resolve: (value: unknown) => void = () => undefined;
        const read = queryClient.fetchQuery({ queryKey: queryKeys.campaigns.visualization("c1"), queryFn: () => new Promise(value => { resolve = value; }) }).catch(() => undefined);
        renderHook(() => useCampaignStream("c1", true), { wrapper });
        const visual = visualizationFixture({ tests_total: 99 });
        act(() => mockEventSource.onmessage?.(new MessageEvent("message", { data: JSON.stringify(makeStats({ execution: { visualization: visual } })) })));
        resolve({ visualization: visualizationFixture({ tests_total: 1 }) }); await read;
        expect(queryClient.getQueryData(queryKeys.campaigns.visualization("c1"))).toMatchObject({ visualization: { tests_total: 99 } });
    });

    it("retains terminal SSE status when an older REST stats request finishes", async () => {
        let resolve: (value: CampaignStats) => void = () => undefined;
        const read = queryClient.fetchQuery({ queryKey: queryKeys.campaigns.stats("c1"), queryFn: () => new Promise<CampaignStats>(value => { resolve = value; }) }).catch(() => undefined);
        renderHook(() => useCampaignStream("c1", true), { wrapper });
        act(() => mockEventSource.onmessage?.(new MessageEvent("message", { data: JSON.stringify(makeStats({ status: "FINISHED" })) })));
        resolve(makeStats({ status: "RUNNING" })); await read;
        expect(queryClient.getQueryData(queryKeys.campaigns.stats("c1"))).toMatchObject({ status: "FINISHED" });
    });

    it("updates campaign detail status on message", () => {
        const stats = makeStats({ status: "RUNNING" });
        const setSpy = vi.spyOn(queryClient, "setQueryData");

        // Seed the detail cache
        queryClient.setQueryData(queryKeys.campaigns.detail("c1"), { id: "c1", status: "CREATED" });

        renderHook(() => useCampaignStream("c1", true), { wrapper });

        act(() => {
            mockEventSource.onmessage?.(new MessageEvent("message", { data: JSON.stringify(stats) }));
        });

        expect(setSpy).toHaveBeenCalledWith(
            queryKeys.campaigns.detail("c1"),
            expect.any(Function),
        );
    });

    it("ignores invalid JSON on message", () => {
        const setSpy = vi.spyOn(queryClient, "setQueryData");

        renderHook(() => useCampaignStream("c1", true), { wrapper });

        act(() => {
            mockEventSource.onmessage?.(new MessageEvent("message", { data: "not json" }));
        });

        expect(setSpy).not.toHaveBeenCalled();
    });

    it("ignores message without campaign_id", () => {
        const setSpy = vi.spyOn(queryClient, "setQueryData");

        renderHook(() => useCampaignStream("c1", true), { wrapper });

        act(() => {
            mockEventSource.onmessage?.(new MessageEvent("message", { data: JSON.stringify({ status: "RUNNING" }) }));
        });

        expect(setSpy).not.toHaveBeenCalled();
    });

    it("ignores message without status", () => {
        const setSpy = vi.spyOn(queryClient, "setQueryData");

        renderHook(() => useCampaignStream("c1", true), { wrapper });

        act(() => {
            mockEventSource.onmessage?.(new MessageEvent("message", { data: JSON.stringify({ campaign_id: "c1" }) }));
        });

        expect(setSpy).not.toHaveBeenCalled();
    });

    it("ignores null values", () => {
        const setSpy = vi.spyOn(queryClient, "setQueryData");

        renderHook(() => useCampaignStream("c1", true), { wrapper });

        act(() => {
            mockEventSource.onmessage?.(new MessageEvent("message", { data: "null" }));
        });

        expect(setSpy).not.toHaveBeenCalled();
    });

    // Findings invalidation on count increase

    it("invalidates findings when count increases", () => {
        const invalidateSpy = vi.spyOn(queryClient, "invalidateQueries");

        renderHook(() => useCampaignStream("c1", true), { wrapper });

        // First message: total findings = 10
        act(() => {
            mockEventSource.onmessage?.(
                new MessageEvent("message", {
                    data: JSON.stringify(makeStats({ timeouts: 4, server_errors: 3, latency_regressions: 2, regex_matches: 1 })),
                }),
            );
        });

        const firstCallCount = invalidateSpy.mock.calls.length;

        // Second message: total findings = 20 (increased)
        act(() => {
            mockEventSource.onmessage?.(
                new MessageEvent("message", {
                    data: JSON.stringify(makeStats({ timeouts: 10, server_errors: 5, latency_regressions: 3, regex_matches: 2 })),
                }),
            );
        });

        // Should have invalidated findings — at least one call made after the count increase
        expect(invalidateSpy.mock.calls.length).toBeGreaterThan(firstCallCount);
    });

    // "done" event

    it("handles done event and closes connection", () => {
        const stats = makeStats({ status: "FINISHED" });
        const invalidateSpy = vi.spyOn(queryClient, "invalidateQueries");

        renderHook(() => useCampaignStream("c1", true), { wrapper });

        // The hook calls es.addEventListener("done", handler)
        // We need to find and call that handler via the mock
        // The mock addEventListener captures calls
        const addEventListenerMock = mockEventSource.addEventListener as ReturnType<typeof vi.fn>;
        if (addEventListenerMock.mock.calls.length > 0) {
            const doneCall = addEventListenerMock.mock.calls.find(
                (call: unknown[]) => call[0] === "done",
            );
            if (doneCall) {
                const handler = doneCall[1] as (e: MessageEvent) => void;
                act(() => {
                    handler(new MessageEvent("done", { data: JSON.stringify(stats) }));
                });

                expect(mockEventSource.close).toHaveBeenCalled();
                expect(invalidateSpy).toHaveBeenCalled();
            }
        }
    });

    // Cleanup on unmount

    it("closes EventSource on unmount", () => {
        const { unmount } = renderHook(() => useCampaignStream("c1", true), { wrapper });

        unmount();

        expect(mockEventSource.close).toHaveBeenCalled();
    });

    // totalFindings helper (indirectly via message)

    it("correctly calculates total findings from stats fields", () => {
        const invalidateSpy = vi.spyOn(queryClient, "invalidateQueries");

        renderHook(() => useCampaignStream("c1", true), { wrapper });

        // Start with no findings
        act(() => {
            mockEventSource.onmessage?.(
                new MessageEvent("message", {
                    data: JSON.stringify(makeStats({ timeouts: 0, server_errors: 0, latency_regressions: 0, regex_matches: 0 })),
                }),
            );
        });

        const callsBefore = invalidateSpy.mock.calls.length;

        // Then send a stats with some findings (total = 10)
        act(() => {
            mockEventSource.onmessage?.(
                new MessageEvent("message", {
                    data: JSON.stringify(makeStats({ timeouts: 3, server_errors: 4, latency_regressions: 2, regex_matches: 1 })),
                }),
            );
        });

        expect(invalidateSpy.mock.calls.length).toBeGreaterThan(callsBefore);
        // The first finding count was 0, new is 10 — should invalidate
    });
});

    it("invalidates for new finding types and cancels a scheduled reconnect on unmount", () => {
        vi.useFakeTimers();
        const invalidate = vi.spyOn(queryClient, "invalidateQueries");
        const constructor = vi.spyOn(globalThis, "EventSource");
        const { unmount } = renderHook(() => useCampaignStream("c1", true), { wrapper });
        act(() => mockEventSource.onmessage?.(new MessageEvent("message", { data: JSON.stringify(makeStats()) })));
        const previous = invalidate.mock.calls.length;
        act(() => mockEventSource.onmessage?.(new MessageEvent("message", { data: JSON.stringify(makeStats({ reflections: 1, open_redirects: 1, response_diffs: 1 })) })));
        expect(invalidate.mock.calls.length).toBeGreaterThan(previous);
        act(() => mockEventSource.onerror?.());
        const calls = constructor.mock.calls.length;
        unmount();
        act(() => vi.advanceTimersByTime(10000));
        expect(constructor.mock.calls).toHaveLength(calls);
        vi.useRealTimers();
    });

// Malformed terminal events must neither poison caches nor disable recovery.
describe("live statistics validation", () => {
    it.each([
        { campaign_id: "c1", status: "FINISHED" },
        makeStats({ status: "FINISHED", tests_total: -1 }),
        { ...makeStats({ status: "FINISHED" }), tests_per_sec: "3" },
        { ...makeStats({ status: "FINISHED" }), recording_selection: [] },
        { ...makeStats({ status: "FINISHED" }), notifications: { critical_count: "4" } },
        { ...makeStats({ status: "FINISHED" }), execution: { visualization: { version: 1, findings_total: 0 } } },
        { ...makeStats({ status: "FINISHED" }), execution: { trends: { scopes: [{ samples: "one" }] } } },
        { ...makeStats({ status: "FINISHED" }), execution: { ml: { enabled: true, fits: "one" } } },
    ])("withholds an invalid frame %# from all caches", invalid => {
        const statsKey = queryKeys.campaigns.stats("c1"), detailKey = queryKeys.campaigns.detail("c1");
        const previous = makeStats();
        queryClient.setQueryData(statsKey, previous); queryClient.setQueryData(detailKey, { id: "c1", status: "RUNNING", name: "Retained" });
        const { result } = renderHook(() => useCampaignStream("c1", true), { wrapper });
        act(() => mockEventSource.onmessage?.(new MessageEvent("message", { data: JSON.stringify(invalid) })));
        expect(queryClient.getQueryData(statsKey)).toEqual(previous);
        expect(queryClient.getQueryData(detailKey)).toMatchObject({ status: "RUNNING", name: "Retained" });
        expect(queryClient.getQueryData(queryKeys.campaigns.visualization("c1"))).toBeUndefined();
        expect(mockEventSource.close).not.toHaveBeenCalled();
        expect(result.current.connectionState).toBe("connecting");
        act(() => mockEventSource.onmessage?.(new MessageEvent("message", { data: JSON.stringify(makeStats({ status: "FINISHED" })) })));
        expect(result.current.connectionState).toBe("complete");
    });
});

// Terminal live events invalidate all pages and selected receipts for this campaign only.
describe("run history completion", () => {
    it("invalidates run history on SSE completion", () => {
        const keys = [campaignRunKeys.page("c1", 0), campaignRunKeys.detail("c1", "run-1")];
        queryClient.setDefaultOptions({ queries: { retry: false, gcTime: Infinity } });
        for (const key of keys) queryClient.setQueryData(key, { retained: true });
        const other = campaignRunKeys.page("other", 0); queryClient.setQueryData(other, []);
        renderHook(() => useCampaignStream("c1", true), { wrapper });
        act(() => mockEventSource.onmessage?.(new MessageEvent("message", { data: JSON.stringify(makeStats({ status: "FINISHED" })) })));
        for (const key of keys) expect(queryClient.getQueryState(key)?.isInvalidated).toBe(true);
        expect(queryClient.getQueryState(other)?.isInvalidated).toBe(false);
    });
});
