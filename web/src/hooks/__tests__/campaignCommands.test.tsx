import { act, renderHook } from "@testing-library/react";
import { focusManager, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { useCampaignCommand } from "../campaignCommands";
import { createTestQueryClient } from "@/test/test-utils";
import { campaignCommandFixture as receipt, campaignCommandResponse } from "@/test/campaign-command-fixtures";
import type { Operation } from "@/types/control-api.generated";

const fetcher = vi.fn();
const tick = async (ms = 5) => { await act(async () => { await vi.advanceTimersByTimeAsync(ms); }); };
const reply = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });
function setup(id = "c1") {
    const client = createTestQueryClient();
    client.setDefaultOptions({ queries: { retry: false, gcTime: Infinity } });
    const wrapper = ({ children }: { children: React.ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>;
    return { client, ...renderHook(() => ({ start: useCampaignCommand("start", id), stop: useCampaignCommand("stop", id) }), { wrapper }) };
}
const posts = () => fetcher.mock.calls.filter(([, init]) => init.method === "POST");
const gets = () => fetcher.mock.calls.filter(([, init]) => init.method === "GET");
beforeEach(() => { vi.useFakeTimers(); focusManager.setFocused(true); fetcher.mockReset(); vi.stubGlobal("fetch", fetcher); });
afterEach(() => { focusManager.setFocused(undefined); vi.unstubAllGlobals(); vi.useRealTimers(); });

describe("durable HTTP campaign attempts", () => {
    it("reuses the saved key after an ambiguous POST failure, including after reload", async () => {
        fetcher.mockRejectedValue(new TypeError("private network details"));
        const first = setup();
        await act(async () => { await expect(first.result.current.start.mutateAsync("c1")).rejects.toThrow("Acceptance is unknown"); }); await tick();
        expect(posts()).toHaveLength(1); const key = posts()[0]![1].headers["idempotency-key"];
        await tick(30_000); expect(posts()).toHaveLength(1);
        first.unmount(); first.client.clear();
        fetcher.mockImplementation(async (_url: string, init: RequestInit) => init.method === "POST" ? campaignCommandResponse(receipt) : reply({ ...receipt, status: "COMPLETED" }));
        const restored = setup(); expect(restored.result.current.start.isUnresolved).toBe(true);
        await act(async () => { await restored.result.current.start.mutateAsync("c1"); }); await tick();
        expect(posts()).toHaveLength(2); expect(posts()[1]![1].headers["idempotency-key"]).toBe(key);
        expect(restored.result.current.start.receipt?.status).toBe("COMPLETED");
        expect(gets()).toHaveLength(1); restored.unmount(); restored.client.clear();
    });
    it("polls an accepted receipt, pauses in hidden tabs, then stops at terminal", async () => {
        let current: Operation = receipt;
        fetcher.mockImplementation(async (_url: string, init: RequestInit) => init.method === "POST" ? campaignCommandResponse(receipt) : reply(current));
        const view = setup();
        await act(async () => { await view.result.current.start.mutateAsync("c1"); }); await tick();
        await tick(2000); expect(gets()).toHaveLength(2);
        focusManager.setFocused(false); await tick(20_000); expect(gets()).toHaveLength(2);
        focusManager.setFocused(true); current = { ...receipt, status: "COMPLETED" }; await tick(2000);
        expect(view.result.current.start.isUnresolved).toBe(false); await tick(30_000); expect(gets()).toHaveLength(3); expect(posts()).toHaveLength(1);
        view.unmount(); view.client.clear();
    });
    it("resumes a receipt after navigation with GET only, and cancels observation on unmount", async () => {
        fetcher.mockImplementation(async (_url: string, init: RequestInit) => init.method === "POST" ? campaignCommandResponse(receipt) : reply(receipt));
        const first = setup(); await act(async () => { await first.result.current.start.mutateAsync("c1"); }); await tick(); first.unmount(); first.client.clear();
        let signal: AbortSignal | undefined;
        fetcher.mockImplementation((_url: string, init: RequestInit) => { signal = init.signal!; return new Promise((_resolve, reject) => signal!.addEventListener("abort", () => reject(new DOMException("Aborted", "AbortError")))); });
        const restored = setup(); await tick(); expect(posts()).toHaveLength(1); expect(gets()).toHaveLength(2);
        restored.unmount(); expect(signal!.aborted).toBe(true); expect(posts()).toHaveLength(1); restored.client.clear();
    });
    it("pauses after a polling error and resumes with GET, never POST", async () => {
        fetcher.mockImplementation(async (_url: string, init: RequestInit) => init.method === "POST" ? campaignCommandResponse(receipt) : reply({ error: "UNAVAILABLE", message: "secret", request_id: "internal" }, 503));
        const view = setup(); await act(async () => { await view.result.current.start.mutateAsync("c1"); }); await tick();
        expect(view.result.current.start.observationError).toBeTruthy(); await tick(60_000); expect(gets()).toHaveLength(1);
        fetcher.mockResolvedValue(reply({ ...receipt, status: "FAILED", error_code: "INVALID_STATE" }));
        act(() => view.result.current.start.resume()); await tick(); expect(view.result.current.start.receipt?.status).toBe("FAILED"); expect(posts()).toHaveLength(1);
        view.unmount(); view.client.clear();
    });
    it("accepts Stop while Start is awaiting its first response", async () => {
        let accept!: (value: Response) => void;
        fetcher.mockImplementation(async (url: string, init: RequestInit) => url.endsWith("/start") ? new Promise<Response>(resolve => { accept = resolve; }) : init.method === "POST" ? campaignCommandResponse({ ...receipt, id: "stop-op", kind: "stop_campaign", status: "COMPLETED" }) : reply(receipt));
        const view = setup(); view.client.setQueryData(["campaigns","detail","c1"],{active_run_id:"55555555-5555-4555-8555-555555555555"}); act(() => view.result.current.start.mutate("c1")); await tick();
        expect(view.result.current.start.isSubmitting).toBe(true); expect(view.result.current.stop.isPending).toBe(false);
        let stopping!: Promise<Operation>;
        act(() => { stopping = view.result.current.stop.mutateAsync("c1"); }); await tick();
        // Stop waits for this Start identity instead of using the preceding run.
        expect(posts()).toHaveLength(1);
        await act(async () => { accept(campaignCommandResponse(receipt)); await stopping; }); await tick();
        expect(posts().map(([url]) => url)).toEqual(["/api/v1/campaigns/c1/start", "/api/v1/campaigns/c1/stop?run_id=55555555-5555-4555-8555-555555555555"]);
        expect(new Headers(posts()[1]![1].headers).has("Idempotency-Key")).toBe(false);
        view.unmount(); view.client.clear();
    });
    it("deduplicates simultaneous submitters and never repeats a POST after acceptance", async () => {
        fetcher.mockImplementation(async (_url: string, init: RequestInit) => init.method === "POST" ? campaignCommandResponse(receipt) : reply(receipt));
        const view = setup();
        await act(async () => { await Promise.all([view.result.current.start.mutateAsync("c1"), view.result.current.start.mutateAsync("c1")]); }); await tick();
        await act(async () => { await view.result.current.start.mutateAsync("c1"); }); expect(posts()).toHaveLength(1);
        view.unmount(); view.client.clear();
    });
    // A command releases submission at receipt acceptance; observation is a separate lifetime.
    it("resolves submission before observation finishes and allows a new command after the terminal receipt", async () => {
        let finish!: (value: Response) => void;
        fetcher.mockImplementation(async (_url: string, init: RequestInit) => init.method === "POST"
            ? campaignCommandResponse(receipt) : new Promise<Response>(resolve => { finish = resolve; }));
        const view = setup();
        await act(async () => { expect(await view.result.current.start.mutateAsync("c1")).toEqual(receipt); }); await tick();
        expect(gets()).toHaveLength(1); expect(view.result.current.start.isSubmitting).toBe(false);
        expect(view.result.current.start.isPending).toBe(true);
        await act(async () => { expect(await view.result.current.start.mutateAsync("c1")).toEqual(receipt); });
        expect(posts()).toHaveLength(1);
        await act(async () => finish(reply({ ...receipt, status: "COMPLETED" }))); await tick();
        expect(view.result.current.start.isPending).toBe(false);
        fetcher.mockResolvedValue(campaignCommandResponse({ ...receipt, id: "next-operation", status: "COMPLETED" }));
        await act(async () => { await view.result.current.start.mutateAsync("c1"); });
        expect(posts()).toHaveLength(2);
        expect(posts()[1]![1].headers["idempotency-key"]).not.toBe(posts()[0]![1].headers["idempotency-key"]);
        view.unmount(); view.client.clear();
    });
    it.each(["FAILED", "INTERRUPTED", "COMPLETED"])("invalidates current data at terminal %s without guessing campaign state", async status => {
        fetcher.mockImplementation(async (_url: string, init: RequestInit) => init.method === "POST" ? campaignCommandResponse({ ...receipt, status }) : reply(receipt));
        const view = setup();
        const keys = [["campaigns", "detail", "c1"], ["campaigns", "list"], ["campaigns", "stats", "c1"], ["campaigns", "runs", "c1", "page", 0]];
        for (const key of keys) view.client.setQueryData(key, { status: "FINISHED" });
        await act(async () => { await view.result.current.start.mutateAsync("c1"); }); await tick();
        expect(view.result.current.start.receipt?.status).toBe(status); expect(view.result.current.start.isPending).toBe(false);
        for (const key of keys) { expect(view.client.getQueryState(key)?.isInvalidated).toBe(true); expect(view.client.getQueryData(key)).toEqual({ status: "FINISHED" }); }
        expect(gets()).toHaveLength(0); expect(posts()).toHaveLength(1); view.unmount(); view.client.clear();
    });
    it("creates a new identity only for an explicit command after terminal completion", async () => {
        fetcher.mockResolvedValue(campaignCommandResponse({ ...receipt, status: "COMPLETED" }));
        const view = setup(); await act(async () => { await view.result.current.start.mutateAsync("c1"); }); await tick();
        fetcher.mockResolvedValue(campaignCommandResponse({ ...receipt, id: "operation-2", status: "COMPLETED" }));
        await act(async () => { await view.result.current.start.mutateAsync("c1"); });
        expect(posts()).toHaveLength(2); expect(posts()[0]![1].headers["idempotency-key"]).not.toBe(posts()[1]![1].headers["idempotency-key"]);
        view.unmount(); view.client.clear();
    });
    it("keeps an idempotency conflict bound to its original key and hides raw diagnostics", async () => {
        fetcher.mockImplementation(async () => reply({ error: "IDEMPOTENCY_CONFLICT", message: "SQL password private", request_id: "internal" }, 409));
        const view = setup();
        for (let i = 0; i < 2; i++) await act(async () => { await expect(view.result.current.start.mutateAsync("c1")).rejects.toThrow("conflicts"); });
        expect(posts()).toHaveLength(2); expect(posts()[0]![1].headers["idempotency-key"]).toBe(posts()[1]![1].headers["idempotency-key"]);
        expect(view.result.current.start.error?.message).not.toContain("password"); view.unmount(); view.client.clear();
    });
    it("bounds automatic observation and allows explicit resumption", async () => {
        fetcher.mockImplementation(async (_url: string, init: RequestInit) => init.method === "POST" ? campaignCommandResponse(receipt) : reply(receipt));
        const view = setup(); await act(async () => { await view.result.current.start.mutateAsync("c1"); }); await tick();
        // Flush each response so the next interval sees the updated bounded counter.
        for (let i = 0; i < 149; i++) await tick(2000);
        expect(gets()).toHaveLength(150); expect(view.result.current.start.observationPaused).toBe(true);
        await tick(20_000); expect(gets()).toHaveLength(150);
        act(() => view.result.current.start.resume()); await tick(); expect(gets()).toHaveLength(151); expect(posts()).toHaveLength(1);
        view.unmount(); view.client.clear();
    });
    it("does not persist configuration, result payloads or credentials", async () => {
        fetcher.mockResolvedValue(campaignCommandResponse({ ...receipt, status: "COMPLETED", result: { token: "secret", config: "private" } }));
        const view = setup(); await act(async () => { await view.result.current.start.mutateAsync("c1"); }); await tick();
        const stored = sessionStorage.getItem("ffuuzz.campaign-command.v1:c1:start")!;
        expect(stored).toContain(receipt.id); expect(stored).not.toMatch(/secret|private|result|token|config/); view.unmount(); view.client.clear();
    });
    it("replaces a pre-terminal campaign read with a fresh observation", async () => {
        const client = createTestQueryClient();
        const key = ["campaigns", "detail", "c1"];
        client.setQueryData(key, { status: "CREATED" });
        let oldSignal: AbortSignal | undefined;
        const read = vi.fn().mockImplementationOnce(({ signal }: { signal: AbortSignal }) => {
            oldSignal = signal;
            return new Promise((_resolve, reject) => signal.addEventListener("abort", () => reject(new DOMException("Aborted", "AbortError"))));
        }).mockResolvedValue({ status: "FINISHED" });
        fetcher.mockImplementation(async () => campaignCommandResponse({ ...receipt, status: "COMPLETED" }));
        const wrapper = ({ children }: { children: React.ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>;
        const view = renderHook(() => ({ command: useCampaignCommand("start", "c1"), campaign: useQuery({ queryKey: key, queryFn: read }) }), { wrapper });
        await tick(); expect(oldSignal?.aborted).toBe(false);
        await act(async () => { await view.result.current.command.mutateAsync("c1"); }); await tick();
        expect(oldSignal?.aborted).toBe(true); expect(read).toHaveBeenCalledTimes(2);
        expect(view.result.current.campaign.data).toEqual({ status: "FINISHED" }); expect(posts()).toHaveLength(1);
        view.unmount(); client.clear();
    });
    it("retains an attempt in memory and reports unavailable session storage", async () => {
        // Hermetic unavailability: replace the storage binding itself instead of
        // patching Storage.prototype. No runner's storage implementation or state
        // leaked by earlier tests can then make the attempt look persistent.
        vi.stubGlobal("sessionStorage", {
            getItem: () => null,
            setItem: () => { throw new Error("Storage disabled"); },
            removeItem: () => {},
        });
        fetcher.mockRejectedValue(new TypeError("Disconnected"));
        const view = setup();
        try {
            await act(async () => { await expect(view.result.current.start.mutateAsync("c1")).rejects.toThrow("Acceptance is unknown"); }); await tick();
            expect(view.result.current.start.attempt?.persistent).toBe(false);
            const key = posts()[0]![1].headers["idempotency-key"];
            await act(async () => { await expect(view.result.current.start.mutateAsync("c1")).rejects.toThrow(); });
            expect(posts()[1]![1].headers["idempotency-key"]).toBe(key);
        } finally { view.unmount(); view.client.clear(); }
    });
    it("keeps the same attempt when an accepted HTTP response body is unreadable", async () => {
        fetcher.mockImplementation(async () => new Response("truncated {", { status: 202, headers: { Location: "/api/v1/operations/operation-1" } }));
        const view = setup();
        for (let i = 0; i < 2; i++) await act(async () => { await expect(view.result.current.start.mutateAsync("c1")).rejects.toThrow("Acceptance is unknown"); });
        expect(posts()[0]![1].headers["idempotency-key"]).toBe(posts()[1]![1].headers["idempotency-key"]);
        expect(gets()).toHaveLength(0); view.unmount(); view.client.clear();
    });
});


describe("run-scoped campaign cancellation", () => {
    const oldRun = "11111111-1111-4111-8111-111111111111";
    const newRun = "22222222-2222-4222-8222-222222222222";
    it.each(["QUEUED", "RUNNING", "COMPLETED"])("targets the accepted %s start instead of an invalidated previous run", async status => {
        const started = { ...receipt, run_id: newRun, status };
        fetcher.mockImplementation(async (url: string, init: RequestInit) => init.method !== "POST" ? reply(started) : url.endsWith("/start") ? campaignCommandResponse(started) : campaignCommandResponse({ ...receipt, id: "stop-op", kind: "stop_campaign", run_id: newRun, status: "COMPLETED" }));
        const view = setup();
        view.client.setQueryData(["campaigns", "detail", "c1"], { active_run_id: oldRun, status: "FINISHED" });
        await act(async () => { await view.result.current.start.mutateAsync("c1"); }); await tick();
        await act(async () => { await view.result.current.stop.mutateAsync("c1"); });
        expect(posts()[1]![0]).toBe(`/api/v1/campaigns/c1/stop?run_id=${newRun}`);
        expect(gets().some(([url]) => url === "/api/v1/campaigns/c1")).toBe(false);
        view.unmount(); view.client.clear();
    });
    it("keeps an ambiguous Stop bound to its run after reload even if a newer run is cached", async () => {
        fetcher.mockRejectedValue(new TypeError("Disconnected"));
        const view = setup(); view.client.setQueryData(["campaigns", "detail", "c1"], { active_run_id: oldRun, status: "RUNNING" });
        await act(async () => { await expect(view.result.current.stop.mutateAsync("c1")).rejects.toThrow("Acceptance is unknown"); });
        expect(new Headers(posts()[0]![1].headers).has("Idempotency-Key")).toBe(false);
        view.unmount(); view.client.clear();
        fetcher.mockResolvedValue(campaignCommandResponse({ ...receipt, id: "stop-op", kind: "stop_campaign", run_id: oldRun, status: "COMPLETED" }));
        const restored = setup(); restored.client.setQueryData(["campaigns", "detail", "c1"], { active_run_id: newRun, status: "RUNNING" });
        await act(async () => { await restored.result.current.stop.mutateAsync("c1"); });
        expect(posts()[1]![0]).toBe(`/api/v1/campaigns/c1/stop?run_id=${oldRun}`);
        expect(new Headers(posts()[1]![1].headers).has("Idempotency-Key")).toBe(false);
        restored.unmount(); restored.client.clear();
    });
    it("does not stop a cached old run when Start acceptance is still unknown", async () => {
        fetcher.mockRejectedValue(new TypeError("Disconnected"));
        const view = setup(); view.client.setQueryData(["campaigns", "detail", "c1"], { active_run_id: oldRun, status: "FINISHED" });
        await act(async () => { await expect(view.result.current.start.mutateAsync("c1")).rejects.toThrow(); });
        await act(async () => { await expect(view.result.current.stop.mutateAsync("c1")).rejects.toThrow("Start receipt is unavailable"); });
        expect(posts()).toHaveLength(1); view.unmount(); view.client.clear();
    });
    it("uses a fresh active cached run without making a campaign read", async () => {
        fetcher.mockResolvedValue(campaignCommandResponse({ ...receipt, id: "stop-op", kind: "stop_campaign", run_id: newRun, status: "COMPLETED" }));
        const view = setup(); view.client.setQueryData(["campaigns", "detail", "c1"], { active_run_id: newRun, status: "RUNNING" });
        await act(async () => { await view.result.current.stop.mutateAsync("c1"); });
        expect(posts()[0]![0]).toBe(`/api/v1/campaigns/c1/stop?run_id=${newRun}`); expect(gets()).toHaveLength(0);
        view.unmount(); view.client.clear();
    });
    it("restores the accepted Start identity after reload", async () => {
        const started = { ...receipt, run_id: newRun };
        fetcher.mockImplementation(async (url: string, init: RequestInit) => init.method !== "POST" ? reply(started) : url.endsWith("/start") ? campaignCommandResponse(started) : campaignCommandResponse({ ...receipt, id: "stop-op", kind: "stop_campaign", run_id: newRun, status: "COMPLETED" }));
        const first = setup(); await act(async () => { await first.result.current.start.mutateAsync("c1"); }); await tick(); first.unmount(); first.client.clear();
        const restored = setup(); restored.client.setQueryData(["campaigns", "detail", "c1"], { active_run_id: oldRun, status: "FINISHED" });
        await act(async () => { await restored.result.current.stop.mutateAsync("c1"); });
        expect(posts()[1]![0]).toBe(`/api/v1/campaigns/c1/stop?run_id=${newRun}`); restored.unmount(); restored.client.clear();
    });
    it("binds Stop to the new run created by Repeat across navigation", async () => {
        const repeated = { ...receipt, kind: "repeat_campaign_run", run_id: newRun };
        fetcher.mockImplementation(async (_url: string, init: RequestInit) => init.method === "POST" ? campaignCommandResponse(repeated) : reply(repeated));
        const firstClient = createTestQueryClient();
        firstClient.setDefaultOptions({ queries: { retry: false, gcTime: Infinity } });
        const wrapper = ({ children }: { children: React.ReactNode }) => <QueryClientProvider client={firstClient}>{children}</QueryClientProvider>;
        const first = renderHook(() => useCampaignCommand("repeat", "c1", oldRun), { wrapper });
        await act(async () => { await first.result.current.mutateAsync("c1"); }); await tick(); first.unmount(); firstClient.clear();
        fetcher.mockResolvedValue(campaignCommandResponse({ ...receipt, kind: "stop_campaign", run_id: newRun, status: "COMPLETED" }));
        const restored = setup(); restored.client.setQueryData(["campaigns", "detail", "c1"], { active_run_id: oldRun, status: "FINISHED" });
        await act(async () => { await restored.result.current.stop.mutateAsync("c1"); });
        expect(posts()[0]![0]).toBe(`/api/v1/campaigns/c1/runs/${oldRun}/repeat`);
        expect(posts()[1]![0]).toBe(`/api/v1/campaigns/c1/stop?run_id=${newRun}`);
        restored.unmount(); restored.client.clear();
    });

});
