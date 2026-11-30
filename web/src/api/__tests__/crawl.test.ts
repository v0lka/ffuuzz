import { afterEach, describe, expect, it, vi } from "vitest";
import { startCrawl } from "../crawl";
import { getCreationOperation } from "../resourceCreation";
import { crawlConfig, crawlOperation } from "@/test/crawl-fixtures";

afterEach(() => vi.unstubAllGlobals());
const accepted = (value: unknown = crawlOperation, status = 202, location = `/api/v1/operations/${crawlOperation.id}`) => new Response(JSON.stringify(value), { status, headers: { Location: location } });

describe("crawl start receipt boundary", () => {
    it("requires a key, sends the draft once and retains only public receipt metadata", async () => {
        const fetcher = vi.fn().mockResolvedValue(accepted({ ...crawlOperation, run_id: "unused-run", result: { config: "private" } })); vi.stubGlobal("fetch", fetcher);
        expect(await startCrawl(crawlConfig, "saved-key")).toEqual(crawlOperation);
        expect(fetcher).toHaveBeenCalledOnce();
        expect(fetcher).toHaveBeenCalledWith("/api/v1/crawl", expect.objectContaining({ method: "POST", headers: { "content-type": "application/json", "idempotency-key": "saved-key" }, body: JSON.stringify(crawlConfig), signal: expect.any(AbortSignal) }));
    });
    it.each(["", "bad key", "bad\nkey", "x".repeat(129), undefined])("rejects an invalid key before sending (%j)", async key => {
        const fetcher = vi.fn(); vi.stubGlobal("fetch", fetcher);
        await expect(startCrawl(crawlConfig, key as string)).rejects.toThrow("identity"); expect(fetcher).not.toHaveBeenCalled();
    });
    it.each([
        ["completed without job", { ...crawlOperation, resource_id: undefined }, 202],
        ["wrong kind", { ...crawlOperation, kind: "create_campaign" }, 202],
        ["bad resource", { ...crawlOperation, resource_id: "../../other" }, 202],
        ["unknown status", { ...crawlOperation, status: "SUCCESS" }, 202],
        ["invalid timestamp", { ...crawlOperation, updated_at: "yesterday" }, 202],
        ["wrong status code", crawlOperation, 200],
        ["missing location", crawlOperation, 202, ""],
        ["foreign location", crawlOperation, 202, "https://other.test/operations/crawl-operation"],
        ["job location", crawlOperation, 202, "/api/v1/crawl/crawl-operation/status"],
    ] as const)("rejects %s without a retry or resource read", async (_name, value, status, location?: string) => {
        const fetcher = vi.fn().mockResolvedValue(accepted(value, status, location)); vi.stubGlobal("fetch", fetcher);
        await expect(startCrawl(crawlConfig, "saved-key")).rejects.toThrow(); expect(fetcher).toHaveBeenCalledOnce();
    });
    it("pins receipt and resource identities during observation", async () => {
        const fetcher = vi.fn().mockResolvedValue(new Response(JSON.stringify({ ...crawlOperation, id: "another-operation" }))); vi.stubGlobal("fetch", fetcher);
        await expect(getCreationOperation("start_crawl", crawlOperation, new AbortController().signal)).rejects.toThrow("receipt");
        fetcher.mockResolvedValue(new Response(JSON.stringify({ ...crawlOperation, resource_id: "22222222-2222-4222-8222-222222222222" })));
        await expect(getCreationOperation("start_crawl", crawlOperation, new AbortController().signal)).rejects.toThrow("receipt");
        expect(fetcher.mock.calls.every(([, init]) => init.method === "GET")).toBe(true);
    });
});
