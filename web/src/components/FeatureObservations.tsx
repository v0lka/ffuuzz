import { additionalFeatureLabels, additionalFeatureNames } from "@/types/features";

const format = (value: unknown, name: string) =>
    typeof value === "number" && Number.isFinite(value)
        ? value.toLocaleString(undefined, { maximumSignificantDigits: 6 }) +
          (name === "reproducibility_rate"
              ? ` (${value.toLocaleString(undefined, { style: "percent", maximumFractionDigits: 1 })})`
              : "")
        : typeof value === "string" && value.length
          ? value
          : "Not measured";

// Render the received snapshot only; schema v1 never inherits current observations.
export function FeatureObservations({
    schemaVersion,
    values,
    missing,
    label = "Additional finding observations",
}: {
    schemaVersion: number;
    values: Record<string, unknown>;
    missing: string[] | null;
    label?: string;
}) {
    return (
        <details className="min-w-0 text-xs">
            <summary className="cursor-pointer">Additional observations (feature schema v{schemaVersion})</summary>
            <div role="group" aria-label={label} className="space-y-3 pt-3 min-w-0">
                {schemaVersion === 1 ? (
                    <p>
                        Legacy feature schema v1: these additional observations were not recorded. A new human review
                        revision can save current prepared features. Saved reviews remain unchanged; no automatic
                        relabeling or retraining occurs.
                    </p>
                ) : schemaVersion !== 2 ? (
                    <p>
                        This feature schema is not supported by the additional-observation view. The received feature
                        data remains available below.
                    </p>
                ) : (
                    <>
                        <dl className="space-y-2">
                            {additionalFeatureNames.map((name) => (
                                <div
                                    key={name}
                                    className="flex flex-wrap justify-between gap-x-4 gap-y-1 border-b border-base-300 pb-1"
                                >
                                    <dt>{additionalFeatureLabels[name]}</dt>
                                    <dd className="font-mono break-all">
                                        {missing?.includes(name) ? "Not measured" : format(values[name], name)}
                                    </dd>
                                </div>
                            ))}
                        </dl>
                        <p>
                            Baseline correlation compares the candidate with the mean of before/after controls across at
                            least 3 complete paired runs. Constant or missing observations have no correlation value.
                            This is descriptive, not statistical proof or exploitability.
                        </p>
                        <p>
                            Controlled reproduction match rate is the saved matched/completed ratio. A measured zero
                            differs from a missing measurement. Missing values are never filled from the current
                            finding.
                        </p>
                    </>
                )}
            </div>
        </details>
    );
}
