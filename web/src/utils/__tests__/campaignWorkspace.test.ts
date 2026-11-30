import { describe, expect, it } from "vitest";
import { campaignWorkspace } from "../campaignWorkspace";

describe("campaign workspace URLs", () => {
    it.each([
        ["", "findings"],
        ["?campaign_run=run-1", "runs"],
        ["?llm_report=report-1", "reports"],
        ["?analysis_job=job-1", "analysis"],
        ["?ml_triage_run=run-1", "analysis"],
        ["?response_cluster=cluster-1", "analysis"],
        ["?campaign_run=run-1&llm_report=report-1&ml_triage_run=triage-1&response_cluster=cluster-1&analysis_job=job-1", "runs"],
        ["?llm_report=report-1&response_cluster=cluster-1", "reports"],
        ["?tab=findings&campaign_run=run-1&llm_report=report-1", "findings"],
        ["?tab=parameters&analysis_job=job-1", "parameters"],
        ["?tab=invalid&campaign_run=run-1", "runs"],
        ["?tab=__proto__", "findings"],
        ["?tab=config", "parameters"], ["?tab=info", "parameters"],
        ["?tab=visualization", "execution"], ["?tab=llmreports", "reports"],
    ])("opens the correct panel for %s", (search, tab) => {
        expect(campaignWorkspace(search).tab).toBe(tab);
    });

    it("keeps the finding timeline within Findings", () => {
        expect(campaignWorkspace("?tab=timeline")).toMatchObject({ tab: "findings", findingsView: "timeline" });
        expect(campaignWorkspace("?tab=findings&findings_view=timeline&campaign_run=run-1")).toMatchObject({ tab: "findings", findingsView: "timeline" });
    });

    it("preserves historical result priority while allowing a deliberate jobs selection", () => {
        const query = "?ml_triage_run=run-1&response_cluster=cluster-1";
        expect(campaignWorkspace(query)).toMatchObject({ tab: "analysis", analysisView: "mltriage" });
        expect(campaignWorkspace(query + "&analysis_view=clusters")).toMatchObject({ analysisView: "clusters" });
        expect(campaignWorkspace(query + "&analysis_view=jobs")).toMatchObject({ analysisView: "jobs" });
        expect(campaignWorkspace("?tab=analysis&analysis_view=clusters")).toMatchObject({ analysisView: "jobs", clusters: false });
    });
});
