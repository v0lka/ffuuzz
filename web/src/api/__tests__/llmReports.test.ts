import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ApiClientError } from "@/api/client";
import { cancelLLMReport, createLLMReport, getLLMReport, hasUnknownReportOutcome, listLLMReports } from "@/api/llmReports";
import { llmReportFixture as report, reportCampaignId as campaignId, reportId } from "@/test/llm-report-fixtures";

const fetcher = vi.fn(), reply = (value: unknown, status = 200) => ({ ok: status < 400, status, json: async () => value });
beforeEach(() => { fetcher.mockReset().mockResolvedValue(reply(report)); vi.stubGlobal("fetch", fetcher); });
afterEach(() => vi.unstubAllGlobals());

describe("Advisory report API boundary", () => {
    it("creates once with explicit JSON, an idempotency key and shared authorization", async () => {
        // Reuse the access module's public session token rather than separate credentials.
        const { setAPIToken } = await import("@/api/access"); setAPIToken("report-test-token");
        await createLLMReport(campaignId, {}, "report-key-123");
        expect(fetcher).toHaveBeenCalledTimes(1);
        const [path, init] = fetcher.mock.calls[0]!;
        expect(path).toBe(`/api/v1/campaigns/${campaignId}/llm-reports`);
        expect(init).toMatchObject({ method: "POST", cache: "no-store", body: "{}" });
        expect(new Headers(init.headers).get("Idempotency-Key")).toBe("report-key-123");
        expect(new Headers(init.headers).get("Authorization")).toBe("Bearer report-test-token");
    });
    it("reads plain-array history with limit 50, offset and an abort signal; discards content and private fields", async () => {
        fetcher.mockResolvedValue(reply([{ ...report, content: "PRIVATE MODEL TEXT", input_json: { secret: "PRIVATE INPUT" }, key_hash: "PRIVATE KEY" }]));
        const controller = new AbortController(), rows = await listLLMReports(campaignId, 50, controller.signal);
        expect(fetcher.mock.calls[0]![0]).toContain("?limit=50&offset=50");
        expect(fetcher.mock.calls[0]![1]).toMatchObject({ signal: controller.signal, cache: "no-store" });
        expect(rows[0]).not.toHaveProperty("content"); expect(JSON.stringify(rows)).not.toContain("PRIVATE");
    });
    it("accepts bodyless 204 history without trying to parse JSON", async () => {
        const json = vi.fn(); fetcher.mockResolvedValue({ status: 204, ok: true, json });
        expect(await listLLMReports(campaignId)).toEqual([]); expect(json).not.toHaveBeenCalled();
    });
    it("encodes path segments and forwards read cancellation", async () => {
        fetcher.mockResolvedValue(reply({ ...report, report_id: "report/one" }));
        const controller = new AbortController(); await getLLMReport(campaignId, "report/one", controller.signal);
        expect(fetcher.mock.calls[0]![0]).toBe("/api/v1/llm-reports/report%2Fone");
        expect(fetcher.mock.calls[0]![1].signal).toBe(controller.signal);
    });
    it("cancels only the chosen report without creating another model request", async () => {
        fetcher.mockResolvedValue(reply({ ...report, status: "cancelled", content: undefined }));
        await cancelLLMReport(campaignId, reportId);
        const [path, init] = fetcher.mock.calls[0]!;
        expect(path).toBe(`/api/v1/llm-reports/${reportId}/cancel`); expect(init.method).toBe("POST");
        expect(new Headers(init.headers).has("Idempotency-Key")).toBe(false); expect(init.body).toBeUndefined();
    });
    it.each([
        { status: "completed" }, { advisory: false }, { selected: 0 }, { selected: 101 }, { selected: 1.5 },
        { outcome_unknown: "false" }, { source_as_of: "bad date" }, { input_sha256: "bad digest" },
        { campaign_id: "another-campaign" }, { report_id: "another-report" }, { content: {} },
    ])("refuses malformed or foreign detail receipts: %j", async change => {
        fetcher.mockResolvedValue(reply({ ...report, ...change }));
        await expect(getLLMReport(campaignId, reportId)).rejects.toThrow("invalid LLM report receipt");
    });
    it("keeps up to 32 KiB of UTF-8 text intact and rejects larger output", async () => {
        const content = "я".repeat(16 * 1024); fetcher.mockResolvedValue(reply({ ...report, content }));
        expect((await getLLMReport(campaignId, reportId)).content).toBe(content);
        fetcher.mockResolvedValue(reply({ ...report, content: content + "я" }));
        await expect(getLLMReport(campaignId, reportId)).rejects.toThrow("invalid LLM report receipt");
    });
    it.each([{ page: { reports: [report] } }, { page: [report, report] }, { page: [{ ...report, campaign_id: "other" }] }, { page: Array.from({ length: 51 }, (_, i) => ({ ...report, report_id: `report-${i}` })) }])("refuses inconsistent history pages", async ({ page }) => {
        fetcher.mockResolvedValue(reply(page)); await expect(listLLMReports(campaignId)).rejects.toThrow("invalid LLM report receipt");
    });
    it("preserves backend error code and request identity without retrying a POST", async () => {
        fetcher.mockResolvedValue(reply({ error: "LLM_REPORT_BUSY", message: "Two report jobs are active", request_id: "report-request-42" }, 429));
        await expect(createLLMReport(campaignId, {}, "key-report-1")).rejects.toMatchObject({ code: "LLM_REPORT_BUSY", requestId: "report-request-42", status: 429 });
        expect(fetcher).toHaveBeenCalledTimes(1);
    });
    it("classifies network/server/timeout failures as uncertain, and explicit rejections as known", () => {
        const error = (status: number, code: string) => new ApiClientError(status, { error: code, message: "report error", request_id: "request-1" });
        expect(hasUnknownReportOutcome(new TypeError("connection lost"))).toBe(true);
        expect(hasUnknownReportOutcome(error(500, "INTERNAL"))).toBe(true);
        expect(hasUnknownReportOutcome(error(408, "TIMEOUT"))).toBe(true);
        expect(hasUnknownReportOutcome(error(499, "CANCELED"))).toBe(true);
        expect(hasUnknownReportOutcome(error(422, "INVALID_SELECTION"))).toBe(false);
        expect(hasUnknownReportOutcome(error(503, "LLM_DISABLED"))).toBe(false);
    });
});
