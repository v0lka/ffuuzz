import { afterEach, describe, expect, it, vi } from "vitest";
import { getCampaignRun, listCampaignRuns } from "@/api/campaignRuns";
import { getCampaign } from "@/api/campaigns";
import { getFinding } from "@/api/findings";
import { setAPIToken } from "@/api/access";
import { campaignRunFixture as run, reproductionFixture as result } from "@/test/campaign-run-fixtures";
import { campaignFixture } from "@/test/api-fixtures";
import { findingFixture } from "@/test/finding-fixtures";

const respond = (value: unknown, status = 200) => vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(status === 204 ? null : JSON.stringify(value), { status })));
afterEach(() => { setAPIToken(""); vi.unstubAllGlobals(); });

// Run boundaries preserve exact identities and bounded public measurements.
describe("campaign run reads", () => {
    it("reads exact seeds and excludes a private configuration from cached receipts", async () => {
        respond({ ...run, config: { private_key: "PRIVATE_SECRET" } });
        const read = await getCampaignRun(run.campaign_id, run.id);
        expect(read).toEqual(run); expect(read.seed).toBe("9223372036854775807"); expect(JSON.stringify(read)).not.toContain("PRIVATE_SECRET");
    });
    it.each(["-1", "-9223372036854775808", "9223372036854775807"])("preserves signed seed %s without converting it to a number", async seed => {
        respond({ ...run, seed }); expect((await getCampaignRun(run.campaign_id, run.id)).seed).toBe(seed);
    });
    it("encodes both identities and forwards access and cancellation", async () => {
        setAPIToken("run-read-token"); const controller = new AbortController();
        respond({ ...run, id: "run/with?characters", campaign_id: "campaign/with?characters" });
        await getCampaignRun("campaign/with?characters", "run/with?characters", controller.signal);
        expect(fetch).toHaveBeenCalledWith("/api/v1/campaigns/campaign%2Fwith%3Fcharacters/runs/run%2Fwith%3Fcharacters", expect.objectContaining({ signal: controller.signal, method: "GET" }));
        expect(new Headers(vi.mocked(fetch).mock.calls[0]![1]?.headers).get("Authorization")).toBe("Bearer run-read-token");
    });
    it("uses bounded paginated GETs and accepts an empty 200 page", async () => {
        respond([]); expect(await listCampaignRuns(run.campaign_id, 20)).toEqual([]);
        expect(fetch).toHaveBeenCalledWith("/api/v1/campaigns/campaign-1/runs?limit=20&offset=20", expect.objectContaining({ method: "GET" }));
    });
    it.each([
        { ...run, campaign_id: "foreign" }, { ...run, id: "other-run" }, { ...run, seed: 9007199254740992 }, { ...run, seed: "9223372036854775808" },
        { ...run, seed: "-9223372036854775809" }, { ...run, tests_done: -1 }, { ...run, observed_findings: -1 }, { ...run, observed_findings: undefined }, { ...run, config_version: 0 }, { ...run, corpus_sha256: "broken" },
        { ...run, execution: { ...run.execution, requests_sent: "11" } }, { ...run, execution: { ...run.execution, requests_sent: -1 } },
        { ...run, status: "UNKNOWN" }, { ...run, recording_ids: [1] },
    ])("rejects malformed or foreign run receipts %#", async value => {
        respond(value); await expect(getCampaignRun(run.campaign_id, run.id)).rejects.toThrow();
    });
    it("rejects mixed-campaign, duplicate and overlarge history pages", async () => {
        for (const rows of [[run, { ...run, id: "run-2", campaign_id: "foreign" }], [run, run], Array.from({ length: 21 }, (_, index) => ({ ...run, id: `run-${index}` }))]) {
            respond(rows); await expect(listCampaignRuns(run.campaign_id)).rejects.toThrow();
        }
    });
    it("preserves an unrecorded input list without inventing an empty selection", async () => {
        respond({ ...run, recording_ids: null }); expect(await getCampaignRun(run.campaign_id, run.id)).toMatchObject({ recording_ids: null });
    });
    it("preserves a 404 instead of choosing a different run", async () => {
        respond({ error: "NOT_FOUND", message: "Run not found", request_id: "run-read-404" }, 404);
        await expect(getCampaignRun(run.campaign_id, "foreign")).rejects.toMatchObject({ status: 404, requestId: "run-read-404" });
    });
});

describe("finding reproduction boundaries", () => {
    it("accepts legacy findings without attempts and current inconclusive measurements", async () => {
        respond(findingFixture); expect(await getFinding(findingFixture.id)).toEqual(findingFixture);
        const finding = { ...findingFixture, run_id: run.id, reproduce_attempt_id: "attempt-1", reproduce_status: "INCONCLUSIVE", reproduce_result: result };
        respond(finding); expect(await getFinding(finding.id)).toEqual(finding);
    });
    it("accepts optional campaign run links and validates their representation", async () => {
        respond({ ...campaignFixture, active_run_id: "run-1" }); expect(await getCampaign(campaignFixture.id)).toMatchObject({ active_run_id: "run-1" });
        respond({ ...campaignFixture, active_run_id: 4 }); await expect(getCampaign(campaignFixture.id)).rejects.toThrow();
    });
    it.each([
        { ...result, runs: 21 }, { ...result, completed_runs: 4 }, { ...result, matched_runs: 2 }, { ...result, healthy_controls: 7 },
        { ...result, samples: Array(61).fill(result.samples![0]) }, { ...result, samples: [{ ...result.samples![0], observed_ms: -1 }] },
        { ...result, samples: [{ ...result.samples![0], run: 4 }] }, { ...result, samples: [{ ...result.samples![0], http_status: 999 }] },
        { ...result, samples: [{ ...result.samples![0], body_sha256: "invalid" }] }, { ...result, error_code: "https://private.test/SECRET" },
    ])("rejects invalid attempt counters or measurements %#", async reproduce_result => {
        respond({ ...findingFixture, reproduce_result }); await expect(getFinding(findingFixture.id)).rejects.toThrow();
    });
    it("projects only bounded public attempt fields", async () => {
        respond({ ...findingFixture, reproduce_result: { ...result, raw_error: "PRIVATE_SECRET", samples: result.samples!.map(sample => ({ ...sample, response_body: "PRIVATE_BODY" })) } });
        const finding = await getFinding(findingFixture.id);
        expect(finding.reproduce_result).toEqual(result); expect(JSON.stringify(finding.reproduce_result)).not.toContain("PRIVATE_");
    });
});
