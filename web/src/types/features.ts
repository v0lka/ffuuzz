// These nine observations were introduced in feature schema v2.
export const additionalFeatureLabels = {
    endpoint_pattern: "Endpoint category",
    mutation_type: "Mutation family",
    baseline_latency_correlation: "Latency baseline correlation (Pearson r)",
    baseline_body_correlation: "Body size baseline correlation (Pearson r)",
    baseline_latency_pairs: "Complete latency pairs",
    baseline_body_pairs: "Complete body size pairs",
    reproducibility_rate: "Controlled reproduction match rate",
    reproduction_completed_runs: "Completed controlled runs",
    reproduction_matched_runs: "Matched controlled runs",
} as const;
export type AdditionalFeatureName = keyof typeof additionalFeatureLabels;
export const additionalFeatureNames = Object.keys(additionalFeatureLabels) as AdditionalFeatureName[];
