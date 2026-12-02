import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { deleteCampaignRunInputs, getCampaignRun } from "../campaignRuns";
import { submitCampaignCommand } from "../campaignCommands";
import { readCampaignConfig } from "../schemas";
import { campaignRunFixture as run } from "@/test/campaign-run-fixtures";
import { campaignCommandFixture, campaignCommandResponse } from "@/test/campaign-command-fixtures";
import { defaultCampaignConfig } from "@/utils/campaignConfig";

const fetcher = vi.fn();
const reply = (value: unknown, status = 200) => new Response(status === 204 ? null : JSON.stringify(value), { status });
beforeEach(() => { fetcher.mockReset(); vi.stubGlobal("fetch", fetcher); });
afterEach(() => vi.unstubAllGlobals());

// Public snapshot metadata remains separate from private inputs and durable repeat acceptance.
describe("saved run input boundaries", () => {
    it("reads retained state, TTL and source identity without exposing private inputs", async () => {
        const value = { ...run, inputs_retained: true, inputs_expire_at: "2030-01-01T00:00:00Z", source_run_id: "11111111-1111-4111-8111-111111111111" };
        fetcher.mockResolvedValueOnce(reply({ ...value, inputs: { cookie: "PRIVATE_COOKIE" }, config: { token: "PRIVATE_TOKEN" } }));
        expect(await getCampaignRun(run.campaign_id, run.id)).toEqual(value);
    });
    it.each([{ inputs_retained: "true" }, { inputs_retained: undefined }, { inputs_expire_at: "tomorrow" }, { source_run_id: "foreign/path" }])("rejects invalid metadata %#", async patch => {
        fetcher.mockResolvedValueOnce(reply({ ...run, ...patch }));
        await expect(getCampaignRun(run.campaign_id, run.id)).rejects.toThrow();
    });
    it("repeats the selected source with one key and no body, projecting the operation receipt", async () => {
        const receipt = { ...campaignCommandFixture, kind: "repeat_campaign_run", resource_id: "campaign/one" };
        fetcher.mockResolvedValueOnce(campaignCommandResponse({ ...receipt, result: { private: "PRIVATE_PLAN" } }));
        expect(await submitCampaignCommand("campaign/one", "repeat", "repeat-key", "source/one")).toEqual(receipt);
        expect(fetcher).toHaveBeenCalledExactlyOnceWith("/api/v1/campaigns/campaign%2Fone/runs/source%2Fone/repeat", { method: "POST", headers: { "idempotency-key": "repeat-key" }, signal: expect.any(AbortSignal) });
    });
    it("rejects a repeat receipt for another action and never follows its result or location", async () => {
        fetcher.mockResolvedValueOnce(campaignCommandResponse(campaignCommandFixture));
        await expect(submitCampaignCommand("campaign-1", "repeat", "key", run.id)).rejects.toThrow("invalid");
        expect(fetcher).toHaveBeenCalledOnce();
    });
    it("requires a source identity before submitting a repeat", async () => {
        await expect(submitCampaignCommand("campaign-1", "repeat", "key")).rejects.toThrow("identity"); expect(fetcher).not.toHaveBeenCalled();
    });
    it("deletes only the snapshot with an empty request and accepts repeated 204 acknowledgements", async () => {
        fetcher.mockImplementation(async () => reply(undefined, 204));
        await deleteCampaignRunInputs("campaign/one", "run/one"); await deleteCampaignRunInputs("campaign/one", "run/one");
        expect(fetcher).toHaveBeenCalledTimes(2);
        for (const [url, init] of fetcher.mock.calls) { expect(url).toBe("/api/v1/campaigns/campaign%2Fone/runs/run%2Fone/inputs"); expect(init.method).toBe("DELETE"); expect(init.body).toBeUndefined(); }
    });
    it("does not treat a different successful response as confirmed deletion", async () => {
        fetcher.mockResolvedValueOnce(reply({ success: true }));
        await expect(deleteCampaignRunInputs(run.campaign_id, run.id)).rejects.toThrow("confirm");
    });
    it.each([{ retain_inputs: "yes" }, { retain_inputs: true, retention_hours: "24" }])("validates the retention setting shape %#", reproducibility => {
        expect(() => readCampaignConfig({ ...defaultCampaignConfig, reproducibility })).toThrow();
    });
});
