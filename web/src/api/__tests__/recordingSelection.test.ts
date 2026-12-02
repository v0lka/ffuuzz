import { afterEach, describe, expect, it, vi } from "vitest";
import { getCampaignStats } from "../campaigns";
import { readCampaignStats } from "../schemas";
import { readCampaignRun } from "../campaignRuns";
import { statsFixture } from "@/test/api-fixtures";
import { campaignRunFixture, runExecutionFixture } from "@/test/campaign-run-fixtures";

afterEach(() => vi.unstubAllGlobals());
const corpus = { ...runExecutionFixture.corpus, available: true, sessions: 2, exchanges: 4 };
const stats = { ...statsFixture, recording_selection: { available: true, selected: 3, found: 2, exchanges: 9 }, execution: { ...runExecutionFixture, corpus, requests_sent: 77 } };

describe("recording selection, sealed corpus and execution counters", () => {
    it("reads selection metadata independently of snapshot exchanges and actual sent requests", async () => {
        vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(JSON.stringify(stats))));
        const value = await getCampaignStats(stats.campaign_id);
        expect(value.recording_selection).toEqual({ available: true, selected: 3, found: 2, exchanges: 9 });
        expect(value.execution?.corpus?.exchanges).toBe(4); expect(value.execution?.requests_sent).toBe(77);
        expect(value).not.toHaveProperty("seeds");
        const changed = readCampaignStats({ ...stats, recording_selection: { available: true, selected: 5, found: 5, exchanges: 20 } });
        expect(changed.execution).toEqual(value.execution);
    });
    it("accepts unavailable selection metadata with the known selection count without erasing run or traffic data", () => {
        const value = readCampaignStats({ ...stats, recording_selection: { available: false, selected: 3, found: 0, exchanges: 0 } });
        expect(value.recording_selection).toEqual({ available: false, selected: 3, found: 0, exchanges: 0 });
        expect(value.execution?.requests_sent).toBe(77); expect(value.execution?.corpus?.exchanges).toBe(4);
    });
    it.each([
        undefined, null, [],
        { available: "false", selected: 3, found: 2, exchanges: 9 },
        { available: true, selected: -1, found: 2, exchanges: 9 },
        { available: true, selected: 3, found: 2.5, exchanges: 9 },
        { available: true, selected: 3, found: 2, exchanges: null },
    ])("rejects malformed selection metadata %j", recording_selection => {
        expect(() => readCampaignStats({ ...stats, recording_selection })).toThrow("statistics");
    });
    it("does not treat the removed seeds field as the new contract", () => {
        const { recording_selection: _selection, ...old } = stats;
        expect(() => readCampaignStats({ ...old, seeds: { sessions_total: 3, sessions_used: 2, exchanges_sent: 9 } })).toThrow("statistics");
    });
    it.each([undefined, null, "4", -1, 0.5])("rejects invalid snapshot exchanges %j for both statistics and run reads", exchanges => {
        expect(() => readCampaignStats({ ...stats, execution: { ...stats.execution, corpus: { ...corpus, exchanges } } })).toThrow();
        expect(() => readCampaignRun({ ...campaignRunFixture, execution: { ...runExecutionFixture, corpus: { ...corpus, exchanges } } }, campaignRunFixture.campaign_id)).toThrow();
    });
    it("keeps the run's sealed exchange count, independently of campaign selection changes", () => {
        const run = readCampaignRun({ ...campaignRunFixture, execution: { ...runExecutionFixture, corpus } }, campaignRunFixture.campaign_id);
        expect(run.execution.corpus.exchanges).toBe(4); expect(run.execution.requests_sent).toBe(11);
    });
});
