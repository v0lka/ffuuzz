import { act, renderHook } from "@testing-library/react";
import { QueryClientProvider, type QueryClient } from "@tanstack/react-query";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { useCampaignCommand } from "../campaignCommands";
import type { CampaignCommand } from "@/api/campaignCommands";
import { createTestQueryClient } from "@/test/test-utils";
import { campaignCommandFixture as receipt, campaignCommandResponse } from "@/test/campaign-command-fixtures";
import { campaignFixture } from "@/test/api-fixtures";
import type { Operation } from "@/types/control-api.generated";

const fetcher = vi.fn();
const runId = receipt.run_id!, source = "11111111-1111-4111-8111-111111111111", newer = "22222222-2222-4222-8222-222222222222";
const tick = async (ms = 5) => { await act(async () => { await vi.advanceTimersByTimeAsync(ms); }); };
const reply = (value: unknown) => new Response(JSON.stringify(value));
const posts = () => fetcher.mock.calls.filter(([, init]) => init.method === "POST");
const accepted = (action: CampaignCommand) => campaignCommandResponse({ ...receipt, kind: action === "repeat" ? "repeat_campaign_run" : `${action}_campaign`, status: "COMPLETED" });
function setup(action: CampaignCommand, shared?: QueryClient) {
    const client = shared ?? createTestQueryClient();
    client.setDefaultOptions({ queries: { retry: false, gcTime: Infinity } });
    const wrapper = ({ children }: { children: React.ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>;
    return { client, ...renderHook(() => useCampaignCommand(action, "c1", action === "repeat" ? source : undefined), { wrapper }) };
}
function stalled(phase: "headers" | "json", init: RequestInit) {
    const signal = init.signal as AbortSignal;
    if (phase === "headers") return new Promise<Response>((_resolve, reject) => signal.addEventListener("abort", () => reject(new DOMException("Aborted", "AbortError")), { once: true }));
    return Promise.resolve(new Response(new ReadableStream({ start(controller) {
        controller.enqueue(new TextEncoder().encode('{"id":'));
        signal.addEventListener("abort", () => controller.error(new DOMException("Aborted", "AbortError")), { once: true });
    } }), { status: 202, headers: { Location: `/api/v1/operations/${receipt.id}` } }));
}
beforeEach(() => { vi.useFakeTimers(); fetcher.mockReset(); vi.stubGlobal("fetch", fetcher); });
afterEach(() => { vi.unstubAllGlobals(); vi.useRealTimers(); });

// A timeout or local cancellation keeps the exact Start/Repeat identity for a deliberate retry.
describe("bounded command submission lifecycle", () => {
    const keyed = (["start", "repeat"] as const).flatMap(action => (["headers", "json"] as const).map(phase => ({ action, phase })));
    it.each(keyed)("retains the $action key after a $phase timeout, including reload", async ({ action, phase }) => {
        fetcher.mockImplementation((_url: string, init: RequestInit) => stalled(phase, init));
        const first = setup(action);
        let result!: Promise<unknown>;
        act(() => { result = first.result.current.mutateAsync("c1").catch(error => error); }); await tick();
        const signal = posts()[0]![1].signal as AbortSignal, key = new Headers(posts()[0]![1].headers).get("Idempotency-Key");
        await tick(10_000);
        expect(await result).toBeInstanceOf(Error); expect(first.result.current.error?.message).toContain("Acceptance is unknown");
        expect(first.result.current.isSubmitting).toBe(false); expect(first.result.current.isUnresolved).toBe(true);
        expect(signal.aborted).toBe(true); expect(posts()).toHaveLength(1);
        first.unmount(); first.client.clear();
        fetcher.mockImplementation(async () => accepted(action));
        const restored = setup(action);
        await act(async () => { await restored.result.current.mutateAsync("c1"); }); await tick();
        expect(posts()).toHaveLength(2); expect(new Headers(posts()[1]![1].headers).get("Idempotency-Key")).toBe(key);
        expect(posts()[1]![0]).toBe(posts()[0]![0]); expect(restored.result.current.receipt?.status).toBe("COMPLETED");
        restored.unmount(); restored.client.clear();
    });
    it.each(keyed.flatMap(value => (["user", "unmount"] as const).map(cause => ({ ...value, cause }))))("cancels $action $phase waiting through $cause without another command", async ({ action, phase, cause }) => {
        fetcher.mockImplementation((_url: string, init: RequestInit) => stalled(phase, init));
        const first = setup(action); let result!: Promise<unknown>;
        act(() => { result = first.result.current.mutateAsync("c1").catch(error => error); }); await tick();
        const signal = posts()[0]![1].signal as AbortSignal, key = new Headers(posts()[0]![1].headers).get("Idempotency-Key");
        if (cause === "user") act(() => first.result.current.cancelSubmission()); else first.unmount();
        await tick(); expect(await result).toBeInstanceOf(Error); expect(signal.aborted).toBe(true); expect(posts()).toHaveLength(1);
        first.unmount(); first.client.clear();
        fetcher.mockImplementation(async () => accepted(action)); const restored = setup(action);
        await act(async () => { await restored.result.current.mutateAsync("c1"); });
        expect(new Headers(posts()[1]![1].headers).get("Idempotency-Key")).toBe(key);
        restored.unmount(); restored.client.clear();
    });

    // Stop preflight and submission consume one budget, rather than resetting after the GET.
    it("bounds a slow Stop preflight and POST together, then retries the same run without a key", async () => {
        let finish!: (response: Response) => void;
        fetcher.mockImplementation((_url: string, init: RequestInit) => init.method === "GET" ? new Promise<Response>(resolve => { finish = resolve; }) : stalled("headers", init));
        const view = setup("stop"); let result!: Promise<unknown>;
        act(() => { result = view.result.current.mutateAsync("c1").catch(error => error); }); await tick(9_000);
        expect(posts()).toHaveLength(0);
        await act(async () => finish(reply({ ...campaignFixture, id: "c1", status: "RUNNING" }))); await tick();
        expect(posts()).toHaveLength(1); await tick(1_000);
        expect(await result).toBeInstanceOf(Error); expect(view.result.current.isSubmitting).toBe(false);
        expect((posts()[0]![1].signal as AbortSignal).aborted).toBe(true);
        view.client.setQueryData(["campaigns", "detail", "c1"], { active_run_id: newer, status: "RUNNING" });
        fetcher.mockImplementation(async () => accepted("stop"));
        await act(async () => { await view.result.current.mutateAsync("c1"); });
        expect(posts().map(([url]) => url)).toEqual([`/api/v1/campaigns/c1/stop?run_id=${runId}`, `/api/v1/campaigns/c1/stop?run_id=${runId}`]);
        expect(posts().every(([, init]) => !new Headers(init.headers).has("Idempotency-Key"))).toBe(true);
        view.unmount(); view.client.clear();
    });
    it("times out a Stop identity read before any POST", async () => {
        fetcher.mockImplementation((_url: string, init: RequestInit) => stalled("headers", init));
        const view = setup("stop"); let result!: Promise<unknown>;
        act(() => { result = view.result.current.mutateAsync("c1").catch(error => error); }); await tick(10_000);
        expect(await result).toBeInstanceOf(Error); expect(posts()).toHaveLength(0);
        expect(fetcher.mock.calls[0]![0]).toBe("/api/v1/campaigns/c1");
        expect((fetcher.mock.calls[0]![1].signal as AbortSignal).aborted).toBe(true);
        view.unmount(); view.client.clear();
    });
    it.each((["start", "repeat"] as const).flatMap(action => (["user", "unmount"] as const).map(cause => ({ action, cause }))))("abandons Stop waiting on $action through $cause without cancelling or later stopping it", async ({ action, cause }) => {
        let accept!: (response: Response) => void;
        // Ignore abort here to verify the caller bounds even a foreign, uncooperative promise.
        fetcher.mockImplementation(() => new Promise<Response>(resolve => { accept = resolve; }));
        const owner = setup(action), stop = setup("stop", owner.client);
        let running!: Promise<Operation>, stopping!: Promise<unknown>;
        act(() => { running = owner.result.current.mutateAsync("c1"); }); await tick();
        const executionSignal = posts()[0]![1].signal as AbortSignal;
        act(() => { stopping = stop.result.current.mutateAsync("c1").catch(error => error); }); await tick();
        expect(posts()).toHaveLength(1);
        if (cause === "user") act(() => stop.result.current.cancelSubmission()); else stop.unmount();
        await tick(); expect(await stopping).toBeInstanceOf(Error); expect(executionSignal.aborted).toBe(false);
        await act(async () => { accept(accepted(action)); await running; }); await tick();
        expect(posts()).toHaveLength(1); expect(owner.result.current.receipt?.status).toBe("COMPLETED");
        stop.unmount(); owner.unmount(); owner.client.clear();
    });
    it("loads legacy Stop journals without sending their old key or choosing a newer cached run", async () => {
        sessionStorage.setItem("ffuuzz.campaign-command.v1:c1:stop", JSON.stringify({ key: "legacy-stop-key", runId }));
        fetcher.mockImplementation(async () => accepted("stop")); const view = setup("stop");
        view.client.setQueryData(["campaigns", "detail", "c1"], { active_run_id: newer, status: "RUNNING" });
        await act(async () => { await view.result.current.mutateAsync("c1"); });
        expect(posts()[0]![0]).toBe(`/api/v1/campaigns/c1/stop?run_id=${runId}`);
        expect(new Headers(posts()[0]![1].headers).has("Idempotency-Key")).toBe(false);
        view.unmount(); view.client.clear();
    });
});
