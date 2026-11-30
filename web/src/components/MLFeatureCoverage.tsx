import { additionalFeatureLabels, additionalFeatureNames } from "@/types/features";
import type { MLTriageDatasetCounts, MLTriageFeatureCoverage } from "@/types/mlTriage";

const splits = ["train", "validation", "test"] as const;
const share = (count: number, total: number) =>
    `${count} / ${total} (${total ? (count / total).toLocaleString(undefined, { style: "percent", maximumFractionDigits: 1 }) : "No examples"})`;

// Coverage describes the saved post-dedup dataset, independently of model quality.
export function MLFeatureCoverage({
    coverage,
    samples,
}: {
    coverage?: MLTriageFeatureCoverage;
    samples: MLTriageDatasetCounts;
}) {
    return (
        <section
            aria-label="Saved model feature coverage"
            className="border border-base-300 rounded-box p-3 text-sm min-w-0 space-y-2"
        >
            {!coverage ? (
                <p>
                    Feature coverage was not recorded for this saved model. Missing coverage is unknown, not zero; the
                    saved model and its predictions remain available.
                </p>
            ) : (
                <details>
                    <summary className="cursor-pointer font-semibold">Feature coverage by split</summary>
                    <div className="space-y-3 pt-3 min-w-0">
                        <p className="text-xs opacity-70">
                            Counts and shares describe examples after deduplication in this saved model's dataset.
                            Presence means an observation was recorded, including a measured zero. It does not establish
                            empirical model quality.
                        </p>
                        <div className="overflow-x-auto">
                            <table className="table table-xs" aria-label="ML model feature coverage">
                                <thead>
                                    <tr>
                                        <th>Recorded observation / source schema</th>
                                        {splits.map((name) => (
                                            <th key={name}>{name}</th>
                                        ))}
                                    </tr>
                                </thead>
                                <tbody>
                                    <tr>
                                        <th scope="row">Legacy examples (v1)</th>
                                        {splits.map((name) => (
                                            <td key={name}>
                                                {share(coverage[name].legacy_examples, samples[name].examples)}
                                            </td>
                                        ))}
                                    </tr>
                                    <tr>
                                        <th scope="row">Current examples (v2)</th>
                                        {splits.map((name) => (
                                            <td key={name}>
                                                {share(coverage[name].current_examples, samples[name].examples)}
                                            </td>
                                        ))}
                                    </tr>
                                    {additionalFeatureNames.map((field) => (
                                        <tr key={field}>
                                            <th scope="row">{additionalFeatureLabels[field]}</th>
                                            {splits.map((name) => (
                                                <td key={name}>
                                                    {share(coverage[name].present[field], samples[name].examples)}
                                                </td>
                                            ))}
                                        </tr>
                                    ))}
                                </tbody>
                            </table>
                        </div>
                        <p className="text-xs opacity-70">
                            Older v1 reviews remain frozen and do not acquire new observations from current findings. A
                            new human review revision can record current prepared features; training again is a separate
                            explicit action.
                        </p>
                        <p className="text-xs opacity-70">
                            Correlations use at least 3 complete paired runs, comparing candidate observations with the
                            mean of before/after controls. Reproduction rate uses saved matched/completed controlled
                            runs. Missing values are not imputed. These observations are descriptive, not proof of
                            vulnerability or exploitability.
                        </p>
                    </div>
                </details>
            )}
        </section>
    );
}
