export const campaignWorkspaceTabs = [
    { id: "execution", label: "Execution" },
    { id: "findings", label: "Findings" },
    { id: "runs", label: "Runs" },
    { id: "analysis", label: "Analysis" },
    { id: "reports", label: "Reports" },
    { id: "parameters", label: "Parameters" },
] as const;

export type CampaignWorkspaceTab = (typeof campaignWorkspaceTabs)[number]["id"];

// A valid explicit tab wins. Otherwise keep the historical saved-link priority.
// Reading a URL never changes it or starts an action.
export function campaignWorkspace(search: string) {
    const params = new URLSearchParams(search);
    const requested = params.get("tab");
    const aliases: Record<string, CampaignWorkspaceTab> = {
        visualization: "execution",
        timeline: "findings",
        llmreports: "reports",
        mltriage: "analysis",
        clusters: "analysis",
        config: "parameters",
        info: "parameters",
    };
    const triage = params.has("ml_triage_run") || params.has("ml_triage_model");
    const clusters = !!params.get("response_cluster");
    const explicit =
        campaignWorkspaceTabs.find((tab) => tab.id === requested)?.id ??
        (requested && Object.prototype.hasOwnProperty.call(aliases, requested) ? aliases[requested] : undefined);
    const tab: CampaignWorkspaceTab =
        explicit ??
        (params.get("campaign_run")
            ? "runs"
            : params.has("llm_report")
              ? "reports"
              : triage || clusters || params.has("analysis_job")
                ? "analysis"
                : "findings");
    const requestedAnalysis = params.get("analysis_view");
    const analysisView =
        requestedAnalysis === "jobs"
            ? "jobs"
            : (requestedAnalysis === "mltriage" || requested === "mltriage") && triage
              ? "mltriage"
              : (requestedAnalysis === "clusters" || requested === "clusters") && clusters
                ? "clusters"
                : triage
                  ? "mltriage"
                  : clusters
                    ? "clusters"
                    : "jobs";
    const findingsView = requested === "timeline" || params.get("findings_view") === "timeline" ? "timeline" : "table";
    return { tab, analysisView, findingsView, triage, clusters } as const;
}
