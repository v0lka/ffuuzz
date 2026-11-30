import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { getCampaign, getCampaignConfig, getCampaignFindings, getCampaignStats, listCampaigns } from "../campaigns";
import { getRecording, listRecordings } from "../recordings";
import { getFinding, listFindings } from "../findings";
import { getConfig, getRuntimeSettings } from "../config";
import { getHealth } from "../health";
import { getCampaignDataset, listFindingAnalyses, listFindingReviews } from "../assessment";
import { listAnalysisJobItems, listAnalysisJobs } from "../analysisJobs";
import { listResponseClusterItems, listResponseClusters } from "../responseClusters";
import { listLLMReports } from "../llmReports";
import { del, get } from "../client";
import { campaignFixture } from "@/test/api-fixtures";

const fetcher = vi.fn();
const json = (value: unknown) => new Response(JSON.stringify(value));
beforeEach(() => vi.stubGlobal("fetch", fetcher.mockReset()));
afterEach(() => vi.unstubAllGlobals());

// Real endpoint decoders must reject an absent entity instead of returning undefined.
const entities: Array<[string, () => Promise<unknown>]> = [
    ["campaign", () => getCampaign("campaign-1")],
    ["campaign configuration", () => getCampaignConfig("campaign-1")],
    ["campaign statistics", () => getCampaignStats("campaign-1")],
    ["recording", () => getRecording("recording-1")],
    ["finding", () => getFinding("finding-1")],
    ["configuration", () => getConfig()],
    ["runtime settings", () => getRuntimeSettings()],
    ["health", () => getHealth()],
];
const legacyLists: Array<[string, () => Promise<unknown>]> = [
    ["campaigns", () => listCampaigns()],
    ["campaign findings", () => getCampaignFindings("campaign-1")],
    ["recordings", () => listRecordings()],
    ["findings", () => listFindings()],
];
const strictPages: Array<[string, () => Promise<unknown>]> = [
    ["reviews", () => listFindingReviews("finding-1")],
    ["analyses", () => listFindingAnalyses("finding-1")],
    ["dataset history", () => getCampaignDataset("campaign-1")],
    ["analysis jobs", () => listAnalysisJobs("campaign-1")],
    ["analysis job items", () => listAnalysisJobItems("job-1")],
    ["saved cluster runs", () => listResponseClusters("campaign-1")],
    ["saved cluster items", () => listResponseClusterItems("run-1")],
    ["LLM report history", () => listLLMReports("campaign-1")],
];

describe("empty response decoding", () => {
    it.each(entities)("rejects HTTP 204 for %s", async (_name, read) => {
        fetcher.mockResolvedValue(new Response(null, { status: 204 }));
        await expect(read()).rejects.toThrow();
        expect(fetcher).toHaveBeenCalledTimes(1);
    });
    it.each([...legacyLists, ...strictPages])("preserves HTTP 204 for the %s list", async (_name, read) => {
        fetcher.mockResolvedValue(new Response(null, { status: 204 }));
        await expect(read()).resolves.toEqual([]);
    });
    it.each(legacyLists)("retains legacy JSON null compatibility for %s", async (_name, read) => {
        fetcher.mockResolvedValue(json(null));
        await expect(read()).resolves.toEqual([]);
    });
    it.each(strictPages)("still rejects malformed JSON null for %s", async (_name, read) => {
        fetcher.mockResolvedValue(json(null));
        await expect(read()).rejects.toThrow();
    });
    it("passes an empty response to a supplied decoder", async () => {
        fetcher.mockResolvedValue(new Response(null, { status: 204 }));
        const decode = vi.fn((value: unknown) => value === undefined ? "empty" : "body");
        await expect(get("/api/v1/test", undefined, undefined, decode)).resolves.toBe("empty");
        expect(decode).toHaveBeenCalledExactlyOnceWith(undefined);
    });
    it("retains raw empty reads and successful void deletions", async () => {
        fetcher.mockImplementation(async () => new Response(null, { status: 204 }));
        await expect(get("/api/v1/test")).resolves.toBeUndefined();
        await expect(del("/api/v1/test")).resolves.toBeUndefined();
    });
    it("still decodes valid entities and preserves cancellation", async () => {
        fetcher.mockResolvedValueOnce(json(campaignFixture));
        await expect(getCampaign(campaignFixture.id)).resolves.toEqual(campaignFixture);
        const abort = new DOMException("Read aborted", "AbortError");
        fetcher.mockRejectedValueOnce(abort);
        await expect(getCampaign(campaignFixture.id)).rejects.toBe(abort);
    });
});
