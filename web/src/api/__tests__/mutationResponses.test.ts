import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { addRecordingsToCampaign, createCampaign, quickCreateCampaign, updateCampaign, validateCampaignConfig } from "../campaigns";
import { updateConfig } from "../config";
import { startCrawl, stopCrawl } from "../crawl";
import { analyzeFinding, reproduceFinding } from "../findings";
import { deleteRecordingsByPrefix, importHAR, importOpenAPI, importRecordings } from "../recordings";
import { createFindingReview } from "../assessment";
import { importGRPCProto, submitGRPCAction } from "../grpc";
import { cancelAnalysisJob, createAnalysisJob, retryAnalysisJob } from "../analysisJobs";
import { cancelLLMReport, createLLMReport } from "../llmReports";
import { createResponseClusters } from "../responseClusters";
import { createMLTriageRun, trainMLTriage } from "../mlTriage";
import { defaultCampaignConfig } from "@/utils/campaignConfig";
import { campaignFixture } from "@/test/api-fixtures";
import { reviewFixture } from "@/test/assessment-fixtures";
import type { CrawlConfig } from "@/types/crawl";
import { API_BASE, delWithParams, get, patch, post, put } from "../client";
import { decoder, object, text } from "../validation";

const fetcher = vi.fn();
const filter = { scheme: "https", host: "example.test", port: 443 };
const file = new File(["{}"], "input.json");
const crawl: CrawlConfig = { target_url: "https://example.test", mode: "http", scope_origins: [], path_prefix: "", max_depth: 1, max_requests: 1, rps: 1, duration_sec: 10, request_timeout_ms: 1000, max_body_bytes: 1000, respect_robots: true, allowed_methods: ["GET"], headers: {}, cookies: {}, login: [] };
const commands: { name: string; submit: () => Promise<unknown>; accepted?: boolean }[] = [
    { name: "create campaign", accepted: true, submit: () => createCampaign({ name: "New", recording_ids: ["r1"], config: defaultCampaignConfig }, "create-key") },
    { name: "edit campaign", submit: () => updateCampaign("c1", { name: "Edited" }) },
    { name: "quick campaign", accepted: true, submit: () => quickCreateCampaign({ name: "Quick", filter }, "quick-key") },
    { name: "validate campaign", submit: () => validateCampaignConfig(defaultCampaignConfig) },
    { name: "add recordings", submit: () => addRecordingsToCampaign("c1", filter) },
    { name: "crawl start", accepted: true, submit: () => startCrawl(crawl, "crawl-attempt") },
    { name: "crawl stop", submit: () => stopCrawl("crawl-1") },
    { name: "save config", submit: () => updateConfig({ workers: 2 }) },
    { name: "import JSON", submit: () => importRecordings([]) },
    { name: "import HAR", submit: () => importHAR(file) },
    { name: "import OpenAPI", submit: () => importOpenAPI(file) },
    { name: "delete prefix", submit: () => deleteRecordingsByPrefix(filter) },
    { name: "reproduce", submit: () => reproduceFinding("finding-1") },
    { name: "analyze", submit: () => analyzeFinding("finding-1") },
    { name: "review", submit: () => createFindingReview("finding-1", { label: "unknown", reviewer: "A", reason: "Review", expected_revision: 0 }) },
    { name: "proto import", submit: () => importGRPCProto([{ name: "api.proto", content: "syntax = 'proto3';" }]) },
    { name: "gRPC command", submit: () => submitGRPCAction("/grpc/replay", {}) },
    { name: "batch analysis", submit: () => createAnalysisJob("c1", { mode: "missing" }, "key") },
    { name: "cancel batch", submit: () => cancelAnalysisJob("job-1") },
    { name: "retry batch", submit: () => retryAnalysisJob("job-1", "retry-key") },
    { name: "create report", submit: () => createLLMReport("c1", {}, "key") },
    { name: "cancel report", submit: () => cancelLLMReport("c1", "report-1") },
    { name: "response clusters", submit: () => createResponseClusters("c1", {}) },
    { name: "saved ML training boundary", submit: () => trainMLTriage("c1", {}) },
    { name: "saved ML run boundary", submit: () => createMLTriageRun("c1", { model_id: "model-1" }) },
];
beforeEach(() => { fetcher.mockReset(); vi.stubGlobal("fetch", fetcher); });
afterEach(() => vi.unstubAllGlobals());

// Every command is checked with an actual Response, including JSON parse failures.
describe.each(commands)("$name response boundary", ({ submit, accepted }) => {
    it.each([null, [], false, { success: true }])("rejects malformed JSON value %j without repeating the command", async value => {
        fetcher.mockImplementation(async () => new Response(JSON.stringify(value), { status: accepted ? 202 : 200 }));
        await expect(submit()).rejects.toThrow(/invalid|inconsistent|receipt/i);
        expect(fetcher).toHaveBeenCalledOnce();
    });
    it("keeps a malformed JSON body as failure without an automatic retry", async () => {
        fetcher.mockImplementation(async () => new Response('{"broken":', { status: accepted ? 202 : 200 }));
        await expect(submit()).rejects.toBeInstanceOf(SyntaxError); expect(fetcher).toHaveBeenCalledOnce();
    });
    it("does not turn an empty acknowledgement into a typed success", async () => {
        fetcher.mockImplementation(async () => new Response(null, { status: 204 }));
        await expect(submit()).rejects.toThrow(); expect(fetcher).toHaveBeenCalledOnce();
    });
});

describe("typed client and resource identity", () => {
    const read = decoder("message", object({ message: text }));
    it.each([post, put, patch, delWithParams])("passes JSON through the supplied decoder", async write => {
        fetcher.mockImplementation(async () => new Response('{"message":123}'));
        await expect(write(`${API_BASE}/example`, {}, read)).rejects.toThrow("invalid message");
    });
    // Typed entity reads reject missing bodies while retaining request cancellation.
    it("rejects an empty typed read and forwards its cancellation signal", async () => {
        const controller = new AbortController(); fetcher.mockResolvedValue(new Response(null, { status: 204 }));
        await expect(get("/read", undefined, controller.signal, read)).rejects.toThrow("invalid message");
        expect(fetcher.mock.calls[0]![1].signal).toBe(controller.signal);
    });
    it("rejects an edited resource or review returned for another identity", async () => {
        fetcher.mockResolvedValueOnce(new Response(JSON.stringify(campaignFixture))).mockResolvedValueOnce(new Response(JSON.stringify({ ...reviewFixture, finding_id: "foreign" })));
        await expect(updateCampaign("different", { name: "Edit" })).rejects.toThrow("selected identity");
        await expect(createFindingReview("finding-1", { label: "unknown", reviewer: "A", reason: "Review", expected_revision: 0 })).rejects.toThrow("selected identity");
    });
    it("checks optional scheduling limits rather than accepting malformed typed values", async () => {
        fetcher.mockResolvedValueOnce(new Response(JSON.stringify({ ...defaultCampaignConfig, limits: { ...defaultCampaignConfig.limits, endpoint_weights: "broken" } })));
        await expect(validateCampaignConfig(defaultCampaignConfig)).rejects.toThrow("invalid campaign configuration");
    });
    it("retains complete scheduling limits and their explicit zero values", async () => {
        const value = { ...defaultCampaignConfig, limits: { ...defaultCampaignConfig.limits, min_tests_per_endpoint: 0, sequence_share: 0, endpoint_weights: [{ path: "/users", method: "GET", weight: 0, disabled: false }] } };
        fetcher.mockResolvedValueOnce(new Response(JSON.stringify(value)));
        await expect(validateCampaignConfig(value)).resolves.toEqual(value);
    });
});

// A boolean expression cannot claim a generic response type at compile time.
if (false) {
    // @ts-expect-error A decoder requires a typed predicate.
    decoder<{ message: string }>("message", (_value: unknown): boolean => true);
    // @ts-expect-error A typed command response requires a decoder.
    post<{ message: string }>("/unverified", {});
}
