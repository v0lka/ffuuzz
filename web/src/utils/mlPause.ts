import type { CampaignMLConfig, MLCapabilities } from "@/types/ml";

export const mlPausedMessage =
    "ML is paused. Disable the saved ML settings explicitly before saving or starting this campaign. Historical observations and human reviews remain available.";
export const hasEnabledML = (config?: CampaignMLConfig) =>
    !!(config?.isolation_forest?.enabled || config?.embeddings?.enabled);

export function campaignDetectorIssue(config?: CampaignMLConfig, capabilities?: MLCapabilities): string | null {
    if (!hasEnabledML(config)) return null;
    if (!capabilities) return "The server has not confirmed detector availability.";
    return capabilities.paused ? mlPausedMessage : null;
}

// Explicit opt-out preserves archived detector parameters and unrelated campaign settings.
export function disableCampaignML(config: CampaignMLConfig): CampaignMLConfig {
    return {
        ...config,
        isolation_forest: { ...config.isolation_forest, enabled: false },
        embeddings: { ...config.embeddings, enabled: false },
    };
}
