import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { submitCampaignCommand } from "../campaignCommands";
import { operationRead } from "../operationTransport";
import { campaignCommandFixture as receipt, campaignCommandResponse } from "@/test/campaign-command-fixtures";

const fetcher = vi.fn();
const runId = "55555555-5555-4555-8555-555555555555";
let bodyReads: number;
let signal: AbortSignal;
function stalled(phase: "headers" | "json" | "error-json", init: RequestInit): Promise<Response> {
    signal = init.signal as AbortSignal;
    if (phase === "headers") return new Promise((_resolve, reject) => signal.addEventListener("abort", () => reject(new DOMException("Aborted", "AbortError")), { once: true }));
    const response = new Response(new ReadableStream({ start(controller) {
        controller.enqueue(new TextEncoder().encode('{"id":'));
        signal.addEventListener("abort", () => controller.error(new DOMException("Aborted", "AbortError")), { once: true });
    } }), { status: phase === "json" ? 202 : 503, headers: { Location: `/api/v1/operations/${receipt.id}` } });
    const read = response.json.bind(response);
    vi.spyOn(response, "json").mockImplementation(() => { bodyReads++; return read(); });
    return Promise.resolve(response);
}
beforeEach(() => { vi.useFakeTimers(); bodyReads = 0; fetcher.mockReset(); vi.stubGlobal("fetch", fetcher); });
afterEach(() => { vi.unstubAllGlobals(); vi.useRealTimers(); });

// The same deadline covers request headers, successful JSON and error-body JSON.
describe("campaign command acceptance deadline", () => {
    it("bounds waiting on a shared promise that cannot consume this caller's signal", async () => {
        const result = operationRead(() => new Promise<never>(() => {})).catch(error => error);
        await vi.advanceTimersByTimeAsync(10_000);
        expect(await result).toMatchObject({ name: "AbortError" }); expect(vi.getTimerCount()).toBe(0);
    });
    it.each((["start", "stop", "repeat"] as const).flatMap(action => (["headers", "json", "error-json"] as const).map(phase => ({ action, phase }))))("bounds $action while waiting for $phase", async ({ action, phase }) => {
        fetcher.mockImplementation((_url: string, init: RequestInit) => stalled(phase, init));
        const result = submitCampaignCommand("c1", action, action === "stop" ? undefined : "same-key", action === "start" ? undefined : runId).catch(error => error);
        await vi.advanceTimersByTimeAsync(0);
        if (phase !== "headers") expect(bodyReads).toBe(1);
        await vi.advanceTimersByTimeAsync(10_000);
        expect(await result).toMatchObject({ name: "AbortError" }); expect(signal.aborted).toBe(true);
        expect(fetcher).toHaveBeenCalledOnce();
        const headers = new Headers(fetcher.mock.calls[0]![1].headers);
        expect(headers.get("Idempotency-Key")).toBe(action === "stop" ? null : "same-key");
        expect(vi.getTimerCount()).toBe(0);
    });
    it.each(["headers", "json"] as const)("accepts explicit cancellation during %s without sending another command", async phase => {
        fetcher.mockImplementation((_url: string, init: RequestInit) => stalled(phase, init));
        const controller = new AbortController();
        const result = submitCampaignCommand("c1", "start", "saved-key", undefined, controller.signal).catch(error => error);
        await vi.advanceTimersByTimeAsync(0); controller.abort();
        expect(await result).toMatchObject({ name: "AbortError" }); expect(signal.aborted).toBe(true);
        expect(fetcher).toHaveBeenCalledOnce(); expect(fetcher.mock.calls[0]![0]).toBe("/api/v1/campaigns/c1/start");
        expect(vi.getTimerCount()).toBe(0);
    });
    it("does not submit an already-cancelled request", async () => {
        const controller = new AbortController(); controller.abort();
        await expect(submitCampaignCommand("c1", "start", "key", undefined, controller.signal)).rejects.toMatchObject({ name: "AbortError" });
        expect(fetcher).not.toHaveBeenCalled(); expect(vi.getTimerCount()).toBe(0);
    });
    it.each([undefined, "old-stop-key", "ignored\nlegacy-key"])("ignores the legacy Stop key %j and binds only the requested run", async key => {
        fetcher.mockResolvedValue(campaignCommandResponse({ ...receipt, kind: "stop_campaign", status: "COMPLETED", run_id: runId }));
        await expect(submitCampaignCommand("c1", "stop", key, runId)).resolves.toMatchObject({ run_id: runId });
        expect(fetcher).toHaveBeenCalledOnce();
        expect(fetcher.mock.calls[0]![0]).toBe(`/api/v1/campaigns/c1/stop?run_id=${runId}`);
        expect(new Headers(fetcher.mock.calls[0]![1].headers).has("Idempotency-Key")).toBe(false);
    });
});
