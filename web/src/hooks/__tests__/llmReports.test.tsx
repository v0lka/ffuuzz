import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, renderHook } from "@testing-library/react";
import { focusManager, onlineManager, QueryClientProvider } from "@tanstack/react-query";
import { createTestQueryClient } from "@/test/test-utils";
import { llmReportKeys, useCancelLLMReport, useCreateLLMReport, useLLMReport, useLLMReports } from "@/hooks/llmReports";
import { llmReportFixture as report, reportCampaignId as campaignId, reportId } from "@/test/llm-report-fixtures";
import type { LLMReport } from "@/types/llmReports";

const fetcher = vi.fn(), reply = (value: unknown, status = 200) => ({ ok: status < 400, status, json: async () => value });
let current: LLMReport;
async function tick(ms = 1) { await act(async () => { await vi.advanceTimersByTimeAsync(ms); }); }
function setup<T>(hook: () => T) {
    const client = createTestQueryClient(), wrapper = ({ children }: { children: React.ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>;
    return { client, ...renderHook(hook, { wrapper }) };
}

// Control time to verify that only active saved reports poll, without model calls.
beforeEach(() => {
    vi.useFakeTimers(); current = { ...report };
    fetcher.mockReset().mockImplementation(async (url: string) => reply(url.includes("?limit=") ? [current] : current)); vi.stubGlobal("fetch", fetcher);
});
afterEach(() => { focusManager.setFocused(undefined); onlineManager.setOnline(true); vi.useRealTimers(); vi.unstubAllGlobals(); });

describe("Report query lifecycle", () => {
    it("polls queued and running reports, then stops at the saved terminal outcome", async () => {
        current = { ...report, status: "queued", content: undefined };
        const view = setup(() => ({ history: useLLMReports(campaignId, 0), detail: useLLMReport(campaignId, reportId) })); await tick(); expect(fetcher).toHaveBeenCalledTimes(2);
        current = { ...current, status: "running" }; await tick(2001); expect(view.result.current.detail.data?.status).toBe("running"); expect(fetcher).toHaveBeenCalledTimes(4);
        current = { ...report }; await tick(2001); expect(view.result.current.detail.data?.status).toBe("succeeded"); expect(fetcher).toHaveBeenCalledTimes(6);
        await tick(40_000); focusManager.setFocused(false); focusManager.setFocused(true); onlineManager.setOnline(false); onlineManager.setOnline(true); await tick();
        expect(fetcher).toHaveBeenCalledTimes(6); expect(fetcher.mock.calls.every(([, init]) => !init.method || init.method === "GET")).toBe(true);
        view.unmount(); await tick(10_000); expect(fetcher).toHaveBeenCalledTimes(6);
    });
    it("stops polling after a read failure and resumes only on explicit refresh", async () => {
        current = { ...report, status: "running", content: undefined };
        const view = setup(() => useLLMReport(campaignId, reportId)); await tick();
        fetcher.mockResolvedValueOnce(reply({ error: "UNAVAILABLE", message: "Cannot read report", request_id: "read-report-42" }, 503));
        await tick(2001); expect(view.result.current.error).toMatchObject({ requestId: "read-report-42" }); await tick(40_000); expect(fetcher).toHaveBeenCalledTimes(2);
        current = { ...report }; await act(async () => { await view.result.current.refetch(); }); await tick(); expect(view.result.current.data?.status).toBe("succeeded"); expect(fetcher).toHaveBeenCalledTimes(3);
    });
    it("cancels an older detail poll before publishing a cancellation receipt", async () => {
        current = { ...report, status: "running", content: undefined };
        let finishCancel!: (response: ReturnType<typeof reply>) => void;
        let finishPoll!: (response: ReturnType<typeof reply>) => void;
        let signal: AbortSignal | null | undefined;
        const cancellation = new Promise<ReturnType<typeof reply>>(resolve => { finishCancel = resolve; });
        const poll = new Promise<ReturnType<typeof reply>>(resolve => { finishPoll = resolve; });
        fetcher.mockResolvedValueOnce(reply(current)).mockImplementation(async (url: string, init?: RequestInit) => {
            if (url.endsWith("/cancel")) return cancellation;
            signal = init?.signal;
            return poll;
        });
        const view = setup(() => ({ detail: useLLMReport(campaignId, reportId), cancel: useCancelLLMReport(campaignId) }));
        await tick();
        expect(view.result.current.detail.data?.status).toBe("running");
        let command!: Promise<void>;
        act(() => { command = view.result.current.cancel.mutateAsync(reportId); });
        await tick(2_001);
        expect(signal).toBeInstanceOf(AbortSignal);
        expect(signal?.aborted).toBe(false);
        await act(async () => { finishCancel(reply({ ...current, status: "cancelled" })); await command; });
        await tick();
        expect(signal?.aborted).toBe(true);
        expect(view.result.current.detail.data?.status).toBe("cancelled");
        await act(async () => finishPoll(reply(current)));
        await tick();
        expect(view.result.current.detail.data?.status).toBe("cancelled");
    });
    it("does not retry failed submissions or invalidate formal findings, labels or deterministic exports", async () => {
        fetcher.mockRejectedValueOnce(new TypeError("Unknown report outcome")); const view = setup(() => useCreateLLMReport(campaignId));
        const key = ["findings", "detail", "finding-1"], original = { status: "CONFIRMED", severity: "HIGH", human_label: "true_positive" };
        view.client.setQueryDefaults(key, { gcTime: Infinity }); view.client.setQueryData(key, original);
        let failure: unknown; await act(async () => { try { await view.result.current.submit({}); } catch (error) { failure = error; } });
        expect(failure).toBeInstanceOf(TypeError); await tick(40_000); expect(fetcher).toHaveBeenCalledTimes(1);
        expect(view.client.getQueryData(key)).toEqual(original); expect(view.client.getQueryState(key)?.isInvalidated).toBe(false);
    });
    it("caches only a valid accepted receipt under the report's campaign identity", async () => {
        const view = setup(() => useCreateLLMReport(campaignId)), key = llmReportKeys.detail(campaignId, reportId); view.client.setQueryDefaults(key, { gcTime: Infinity });
        await act(async () => { await view.result.current.submit({}); }); await tick();
        expect(view.client.getQueryData(key)).toMatchObject(report); expect(fetcher).toHaveBeenCalledTimes(1);
    });
    it("bounds receipt waiting and keeps the original identity without resubmitting", async () => {
        fetcher.mockImplementationOnce(() => new Promise<Response>(() => {}));
        const view = setup(() => useCreateLLMReport(campaignId));
        let pending!: Promise<unknown>;
        act(() => { pending = view.result.current.submit({}).catch(error => error); });
        await tick(10_001);
        expect(await pending).toMatchObject({ name: "AbortError" });
        expect(view.result.current.attempt).toMatchObject({ phase: "unknown" });
        expect(fetcher).toHaveBeenCalledOnce();
        expect(fetcher.mock.calls[0]![1].signal.aborted).toBe(true);
    });
});
