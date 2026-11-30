import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, renderHook } from "@testing-library/react";
import { QueryClientProvider } from "@tanstack/react-query";
import { createTestQueryClient } from "@/test/test-utils";
import { useAnalysisJob, useAnalysisJobItems, useAnalysisJobs } from "@/hooks/analysisJobs";
import { jobFixture, jobItemFixture } from "@/test/analysis-job-fixtures";
import type { AnalysisJob } from "@/types/analysisJobs";

const fetcher = vi.fn(); let job: AnalysisJob; let broken: boolean;
async function tick(ms = 1) { await act(async () => { await vi.advanceTimersByTimeAsync(ms); }); }
const reply = (value: unknown, status = 200) => ({ ok: status < 400, status, json: async () => value });
function setup<T>(hook: () => T) { const client = createTestQueryClient(); const wrapper = ({ children }: { children: React.ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>; return { client, ...renderHook(hook, { wrapper }) }; }
beforeEach(() => {
    vi.useFakeTimers(); job = { ...jobFixture }; broken = false;
    fetcher.mockReset().mockImplementation(async (url: string) => broken ? reply({ error: "READ_UNAVAILABLE", message: "Unavailable", request_id: "poll-read" }, 503) : reply(url.includes("/items?") ? [jobItemFixture] : url.includes("/analysis-jobs?") ? [job] : job)); vi.stubGlobal("fetch", fetcher);
});
afterEach(() => { vi.useRealTimers(); vi.unstubAllGlobals(); });

describe("Durable analysis job polling", () => {
    it("polls an active job including stop requested and stops at terminal", async () => {
        const view = setup(() => useAnalysisJob("job-1")); await tick(); expect(view.result.current.data?.status).toBe("running");
        job = { ...job, cancel_requested: true }; await tick(2010); expect(view.result.current.data?.cancel_requested).toBe(true); const activeCalls = fetcher.mock.calls.length; await tick(2010); expect(fetcher.mock.calls.length).toBeGreaterThan(activeCalls);
        job = { ...job, status: "cancelled", queued: 0, running: 0, cancelled: 3 }; await tick(2010); expect(view.result.current.data?.status).toBe("cancelled"); const terminalCalls = fetcher.mock.calls.length; await tick(10_000); expect(fetcher).toHaveBeenCalledTimes(terminalCalls); expect(fetcher.mock.calls.every(([, init]) => init.method === "GET")).toBe(true);
    });
    it("pauses on a read error and resumes only through an explicit refresh", async () => {
        const view = setup(() => useAnalysisJob("job-1")); await tick(); broken = true; await tick(2010); expect(view.result.current.error).toMatchObject({ requestId: "poll-read" }); const calls = fetcher.mock.calls.length; await tick(10_000); expect(fetcher).toHaveBeenCalledTimes(calls);
        broken = false; await act(async () => { await view.result.current.refetch(); }); await tick(2010); expect(fetcher.mock.calls.length).toBeGreaterThan(calls + 1); view.unmount(); const unmounted = fetcher.mock.calls.length; await tick(10_000); expect(fetcher).toHaveBeenCalledTimes(unmounted);
    });
    it("polls history only while a saved job is active and never submits on mount", async () => {
        const view = setup(() => useAnalysisJobs("campaign-1", 0)); await tick(); await tick(2010); expect(fetcher.mock.calls.length).toBeGreaterThan(1); job = { ...job, status: "interrupted" }; await tick(2010); const calls = fetcher.mock.calls.length; await tick(10_000); expect(fetcher).toHaveBeenCalledTimes(calls); expect(view.result.current.data?.[0]?.status).toBe("interrupted"); expect(fetcher.mock.calls.every(([, init]) => init.method === "GET")).toBe(true);
    });
    it("stops item polling after read failure and does not cancel on unmount", async () => {
        const view = setup(() => useAnalysisJobItems("job-1", 50, true)); await tick(); expect(fetcher.mock.calls[0]![0]).toContain("offset=50"); broken = true; await tick(2010); const calls = fetcher.mock.calls.length; await tick(10_000); expect(fetcher).toHaveBeenCalledTimes(calls); expect(view.result.current.error).toMatchObject({ code: "READ_UNAVAILABLE" }); view.unmount(); await tick(10_000); expect(fetcher).toHaveBeenCalledTimes(calls); expect(fetcher.mock.calls.every(([, init]) => init.method === "GET")).toBe(true);
    });
});
