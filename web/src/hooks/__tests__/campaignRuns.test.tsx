import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, renderHook } from "@testing-library/react";
import { focusManager, QueryClientProvider } from "@tanstack/react-query";
import { campaignRunKeys, useCampaignRun, useCampaignRunChanges, useCampaignRuns } from "@/hooks/campaignRuns";
import { useStartCampaign, useStopCampaign } from "@/hooks/queries";
import { createTestQueryClient } from "@/test/test-utils";
import { campaignRunFixture as run } from "@/test/campaign-run-fixtures";
import type { CampaignStatus } from "@/types/api";
import { campaignCommandFixture, campaignCommandResponse } from "@/test/campaign-command-fixtures";

const fetcher = vi.fn(), reply = (value: unknown, status = 200) => new Response(JSON.stringify(value), { status });
const tick = async (ms = 1) => { await act(async () => { await vi.advanceTimersByTimeAsync(ms); }); };
function setup<T>(hook: () => T) {
    const client = createTestQueryClient(); client.setDefaultOptions({ queries: { retry: false, gcTime: Infinity } });
    const wrapper = ({ children }: { children: React.ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>;
    return { client, ...renderHook(hook, { wrapper }) };
}
beforeEach(() => { vi.useFakeTimers(); focusManager.setFocused(true); fetcher.mockReset().mockImplementation(async (url: string) => reply(url.includes("?limit=") ? [run] : run)); vi.stubGlobal("fetch", fetcher); });
afterEach(() => { focusManager.setFocused(undefined); vi.useRealTimers(); vi.unstubAllGlobals(); });

// Observing history never repeats accepted run commands or changes manual-attempt data.
describe("campaign run observation", () => {
    it("polls active receipts, pauses in hidden tabs and stops on terminal detail", async () => {
        let current = { ...run, status: "RUNNING" as CampaignStatus };
        fetcher.mockImplementation(async () => reply(current));
        const view = setup(() => useCampaignRun(run.campaign_id, run.id)); await tick();
        await tick(5000); expect(fetcher).toHaveBeenCalledTimes(2);
        focusManager.setFocused(false); await tick(20_000); expect(fetcher).toHaveBeenCalledTimes(2);
        focusManager.setFocused(true); current = run; await tick(5000); expect(view.result.current.data?.status).toBe("FINISHED");
        await tick(20_000); expect(fetcher).toHaveBeenCalledTimes(3);
        view.unmount(); view.client.clear();
    });
    it("retains a history snapshot after errors and waits for explicit retry", async () => {
        const view = setup(() => useCampaignRuns(run.campaign_id, 0, "RUNNING")); await tick();
        fetcher.mockResolvedValueOnce(reply({ error: "UNAVAILABLE", message: "Cannot read runs", request_id: "run-history-503" }, 503));
        await tick(5000); expect(view.result.current.error).toMatchObject({ requestId: "run-history-503" }); expect(view.result.current.data).toEqual([run]);
        await tick(30_000); expect(fetcher).toHaveBeenCalledTimes(2);
        await act(async () => { await view.result.current.refetch(); }); expect(fetcher).toHaveBeenCalledTimes(3);
        view.unmount(); view.client.clear();
    });
    it("separates pagination and campaign identities and forwards a live signal", async () => {
        let offset = 0;
        const view = setup(() => useCampaignRuns(run.campaign_id, offset, "FINISHED")); await tick(); offset = 20; view.rerender(); await tick();
        expect(fetcher.mock.calls.map(([url]) => url)).toEqual(["/api/v1/campaigns/campaign-1/runs?limit=20&offset=0", "/api/v1/campaigns/campaign-1/runs?limit=20&offset=20"]);
        expect(fetcher.mock.calls.every(([, init]) => init.signal instanceof AbortSignal && init.method === "GET")).toBe(true);
        expect(view.client.getQueryData(campaignRunKeys.page(run.campaign_id, 0))).toEqual([run]);
        view.unmount(); view.client.clear();
    });
    it.each(["start", "stop"] as const)("invalidates both run pages and details after %s without repeating the command", async action => {
        fetcher.mockImplementation(async () => campaignCommandResponse({ ...campaignCommandFixture, kind: `${action}_campaign`, status: "COMPLETED" }));
        const view = setup(action === "start" ? useStartCampaign : useStopCampaign);
        const keys = [campaignRunKeys.page(run.campaign_id, 0), campaignRunKeys.page(run.campaign_id, 20), campaignRunKeys.detail(run.campaign_id, run.id)];
        for (const key of keys) view.client.setQueryData(key, run);
        const findingKey = ["findings", "detail", "f1"]; view.client.setQueryData(["campaigns","detail",run.campaign_id],{active_run_id:"55555555-5555-4555-8555-555555555555",status:"RUNNING"}); view.client.setQueryData(findingKey, { reproduce_result: { completed_runs: 2 } });
        await act(async () => { await view.result.current.mutateAsync(run.campaign_id); });
        for (const key of keys) expect(view.client.getQueryState(key)?.isInvalidated).toBe(true);
        expect(view.client.getQueryState(findingKey)?.isInvalidated).toBe(false);
        await tick(20_000); expect(fetcher).toHaveBeenCalledTimes(1);
        view.unmount(); view.client.clear();
    });
    it.each(["FINISHED", "STOPPED", "FAILED"] as const)("invalidates history when REST observes %s", status => {
        let current: CampaignStatus = "RUNNING";
        const view = setup(() => useCampaignRunChanges(run.campaign_id, current, run.id));
        const key = campaignRunKeys.page(run.campaign_id, 0); view.client.setQueryData(key, [run]);
        current = status; view.rerender(); expect(view.client.getQueryState(key)?.isInvalidated).toBe(true);
        view.unmount(); view.client.clear();
    });
    it("invalidates history when a new main run identity is observed", () => {
        let id = run.id;
        const view = setup(() => useCampaignRunChanges(run.campaign_id, "RUNNING", id));
        const key = campaignRunKeys.page(run.campaign_id, 0); view.client.setQueryData(key, [run]);
        id = "run-2"; view.rerender(); expect(view.client.getQueryState(key)?.isInvalidated).toBe(true);
        view.unmount(); view.client.clear();
    });
});
