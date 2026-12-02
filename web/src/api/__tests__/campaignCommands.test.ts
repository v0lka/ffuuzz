import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { getCampaignOperation, readCampaignOperation, submitCampaignCommand } from "../campaignCommands";
import { campaignCommandFixture as receipt, campaignCommandResponse } from "@/test/campaign-command-fixtures";
import { getCreationOperation, readCreationOperation } from "../campaignCreation";
import { creationFixture } from "@/test/campaign-creation-fixtures";

const fetcher = vi.fn();
beforeEach(() => { fetcher.mockReset(); vi.stubGlobal("fetch", fetcher); });
afterEach(() => { vi.unstubAllGlobals(); vi.useRealTimers(); });

describe("HTTP campaign command receipts", () => {
    it.each([
        () => getCampaignOperation("c1", "start", receipt.id),
        () => getCreationOperation("create_campaign", creationFixture, new AbortController().signal),
    ])("rejects an empty observation without repeating a side effect", async read => {
        fetcher.mockResolvedValue(new Response(null, { status: 204 }));
        await expect(read()).rejects.toThrow("invalid");
        expect(fetcher).toHaveBeenCalledOnce(); expect(fetcher.mock.calls[0]![1].method).toBe("GET");
    });
    it("retains a command run while projecting away private data and irrelevant creation runs", () => {
        const run_id = "11111111-1111-4111-8111-111111111111";
        expect(readCampaignOperation({ ...receipt, run_id, result: { config: "private" }, secret: "private" }, "c1", "start")).toEqual({ ...receipt, run_id });
        expect(readCreationOperation({ ...creationFixture, run_id, result: { config: "private" } }, "create_campaign")).toEqual(creationFixture);
    });
    it.each(["start", "stop"] as const)("submits %s with its encoded identity and no body", async action => {
        const operation = { ...receipt, kind: `${action}_campaign`, result: { secret: "private" } };
        fetcher.mockResolvedValue(campaignCommandResponse(operation));
        expect(await submitCampaignCommand("c/one", action, "same-key",action==="stop" ? "55555555-5555-4555-8555-555555555555" : undefined)).toEqual({ ...receipt, kind: `${action}_campaign` });
        expect(fetcher).toHaveBeenCalledExactlyOnceWith(`/api/v1/campaigns/c%2Fone/${action}${action==="stop" ? "?run_id=55555555-5555-4555-8555-555555555555" : ""}`, { method: "POST", headers: action === "stop" ? {} : { "idempotency-key": "same-key" }, signal: expect.any(AbortSignal) });
    });
    it.each(["", "x".repeat(129), "bad\nkey"])("rejects an invalid key before HTTP", async key => {
        await expect(submitCampaignCommand("c1", "start", key)).rejects.toThrow("identity"); expect(fetcher).not.toHaveBeenCalled();
    });
    it.each([
        { id: "" }, { kind: "stop_campaign" }, { status: "RUNNING_NOW" }, { resource_id: "foreign" },
        { run_id: "invalid" }, { created_at: "invalid" }, { updated_at: 123 }, { error_code: "SQL private diagnostics" },
    ])("rejects malformed or foreign receipts %j", patch => {
        expect(() => readCampaignOperation({ ...receipt, ...patch }, "c1", "start")).toThrow("invalid");
    });
    it("allows an absent resource and a terminal failure without treating it as campaign success", () => {
        expect(readCampaignOperation({ ...receipt, status: "FAILED", error_code: "INVALID_STATE" }, "c1", "start")).toMatchObject({ status: "FAILED" });
    });
    it.each([undefined, "https://attacker.test/api/v1/operations/operation-1", "/api/v1/operations/foreign"])("rejects an unrelated Location %s without following it", async location => {
        fetcher.mockResolvedValue(new Response(JSON.stringify(receipt), { status: 202, headers: location ? { Location: location } : {} }));
        await expect(submitCampaignCommand("c1", "start", "key")).rejects.toThrow("location"); expect(fetcher).toHaveBeenCalledOnce();
    });
    it("requires HTTP 202 rather than deriving acceptance from a campaign object", async () => {
        fetcher.mockResolvedValue(new Response(JSON.stringify(receipt), { status: 200 }));
        await expect(submitCampaignCommand("c1", "start", "key")).rejects.toThrow("acceptance");
    });
    it("forwards observer cancellation and validates the selected receipt", async () => {
        const controller = new AbortController();
        fetcher.mockImplementation((_url: string, init: RequestInit) => new Promise((_resolve, reject) => init.signal!.addEventListener("abort", () => reject(new DOMException("Aborted", "AbortError")))));
        const pending = getCampaignOperation("c1", "start", receipt.id, controller.signal); controller.abort();
        await expect(pending).rejects.toMatchObject({ name: "AbortError" });
        fetcher.mockResolvedValue(new Response(JSON.stringify({ ...receipt, id: "foreign" })));
        await expect(getCampaignOperation("c1", "start", receipt.id)).rejects.toThrow("invalid");
    });
    it("bounds a hanging observation without issuing a command", async () => {
        vi.useFakeTimers();
        fetcher.mockImplementation((_url: string, init: RequestInit) => new Promise((_resolve, reject) => init.signal!.addEventListener("abort", () => reject(new DOMException("Aborted", "AbortError")))));
        const pending = getCampaignOperation("c1", "start", receipt.id).catch(error => error);
        await vi.advanceTimersByTimeAsync(10_000); expect(await pending).toMatchObject({ name: "AbortError" });
        expect(fetcher.mock.calls[0]![1].method).toBe("GET");
    });
    it("rejects a Stop receipt for a different run", async () => {
        fetcher.mockResolvedValue(campaignCommandResponse({ ...receipt, kind: "stop_campaign", status: "COMPLETED", run_id: "11111111-1111-4111-8111-111111111111" }));
        await expect(submitCampaignCommand("c1", "stop", "stop-key", "22222222-2222-4222-8222-222222222222")).rejects.toThrow("different stopped run");
        expect(fetcher).toHaveBeenCalledOnce();
    });

});
