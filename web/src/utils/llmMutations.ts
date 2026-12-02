import type { CampaignConfig, LLMMutationConfig } from "@/types/api";

// Keep defaults implicit in legacy and untouched drafts; zero requests the server default.
export const llmMutationLimits = [
    { key: "max_targets", label: "JSON string fields", defaultValue: 8, max: 32 },
    { key: "max_payloads", label: "Generated payloads", defaultValue: 16, max: 32 },
    { key: "timeout_sec", label: "Preparation timeout (seconds)", defaultValue: 120, max: 300 },
] as const;

export function llmMutationConfigError(config?: LLMMutationConfig): string | null {
    if (!config) return null;
    if (typeof config.enabled !== "boolean") return "Choose whether LLM mutations are enabled.";
    for (const limit of llmMutationLimits) {
        const value = config[limit.key];
        if (value === undefined) continue;
        if (!Number.isInteger(value) || value < 0 || value > limit.max)
            return `${limit.label} must be a whole number from 1 to ${limit.max}, or 0 for the default (${limit.defaultValue}).`;
        if (!config.enabled && value !== 0)
            return "LLM mutation limits require enabled LLM mutations. Enable them or switch them off to clear the limits.";
    }
    return null;
}

// Disabled updates carry only the opt-out flag, without inactive preparation budgets.
export function withLLMMutationConfig(config: CampaignConfig): CampaignConfig {
    return config.mutations.llm?.enabled === false
        ? { ...config, mutations: { ...config.mutations, llm: { enabled: false } } }
        : config;
}
