import type { FindingType } from "@/types/api";
import type { MLScore } from "@/types/ml";
import { mlAdvisory, mlReasonLabel, mlStateLabel } from "@/utils/ml";

const number = (value: unknown) =>
    typeof value === "number" && Number.isFinite(value) ? String(value) : "Unavailable";
const integer = (value: unknown) =>
    typeof value === "number" && Number.isSafeInteger(value) && value >= 0 ? String(value) : "Unavailable";
const time = (value: string) => (Number.isFinite(Date.parse(value)) ? value : "Unavailable");

// Render a fixed metadata allowlist; raw bodies, vectors and extra fields stay out of this card.
export function MLFindingEvidence({ receipt, type }: { receipt?: MLScore; type: FindingType }) {
    const expectedDetector = type === "ISOLATION_FOREST_ANOMALY" ? "isolation_forest" : "embeddings";
    const matching = receipt?.detector === expectedDetector;
    const maxScore = expectedDetector === "isolation_forest" ? 1 : 2;
    const scored =
        matching &&
        receipt.state === "ready" &&
        typeof receipt.score === "number" &&
        Number.isFinite(receipt.score) &&
        receipt.score >= 0 &&
        receipt.score <= maxScore &&
        Number.isFinite(receipt.threshold) &&
        receipt.threshold >= 0 &&
        receipt.threshold <= maxScore;
    return (
        <section aria-label="ML finding evidence" className="card bg-base-200 min-w-0">
            <div className="card-body p-4 text-sm space-y-3">
                <h3 className="font-semibold">ML finding evidence</h3>
                <p className="opacity-70">{mlAdvisory}</p>
                {!receipt || !matching ? (
                    <p>ML metadata unavailable or inconsistent with the finding type. No score can be inferred.</p>
                ) : (
                    <>
                        <p>
                            Detector: {expectedDetector === "isolation_forest" ? "Isolation Forest" : "Embeddings"} ·
                            State: {mlStateLabel(receipt.state)}
                        </p>
                        {receipt.reason_code && (
                            <p className="break-words">Reason: {mlReasonLabel(receipt.reason_code)}</p>
                        )}
                        <p>
                            {expectedDetector === "isolation_forest" ? "Anomaly score" : "Cosine distance"}:{" "}
                            <strong>{scored ? number(receipt.score) : "Unavailable"}</strong> · Threshold:{" "}
                            {number(receipt.threshold)}
                        </p>
                        <p className="text-xs opacity-70">
                            {expectedDetector === "isolation_forest"
                                ? "Higher scores indicate more unusual response features relative to the healthy baseline."
                                : "Larger cosine distances indicate responses farther from the healthy baseline."}{" "}
                            Scores are not vulnerability probabilities. Missing scores are not zero.
                        </p>
                        <dl className="grid sm:grid-cols-2 gap-3">
                            <div>
                                <dt className="opacity-70">Algorithm version</dt>
                                <dd className="break-all">{receipt.algorithm_version || "Unavailable"}</dd>
                            </div>
                            <div>
                                <dt className="opacity-70">Feature schema version</dt>
                                <dd>{integer(receipt.feature_schema_version)}</dd>
                            </div>
                            <div>
                                <dt className="opacity-70">Seed</dt>
                                <dd>{integer(receipt.seed)}</dd>
                            </div>
                            <div>
                                <dt className="opacity-70">Baseline samples</dt>
                                <dd>{integer(receipt.samples)}</dd>
                            </div>
                            <div>
                                <dt className="opacity-70">Measured at</dt>
                                <dd className="break-all">{time(receipt.measured_at)}</dd>
                            </div>
                            <div>
                                <dt className="opacity-70">Baseline expires at</dt>
                                <dd className="break-all">{time(receipt.expires_at)}</dd>
                            </div>
                            <div className="sm:col-span-2">
                                <dt className="opacity-70">Scope SHA-256</dt>
                                <dd className="font-mono text-xs break-all">{receipt.scope_sha256 || "Unavailable"}</dd>
                            </div>
                            <div className="sm:col-span-2">
                                <dt className="opacity-70">Input SHA-256</dt>
                                <dd className="font-mono text-xs break-all">{receipt.input_sha256 || "Unavailable"}</dd>
                            </div>
                            {receipt.model && (
                                <div className="sm:col-span-2">
                                    <dt className="opacity-70">Model</dt>
                                    <dd className="break-all">{receipt.model}</dd>
                                </div>
                            )}
                            {receipt.model_digest && (
                                <div className="sm:col-span-2">
                                    <dt className="opacity-70">Model digest</dt>
                                    <dd className="font-mono text-xs break-all">{receipt.model_digest}</dd>
                                </div>
                            )}
                            {receipt.dimension !== undefined && (
                                <div>
                                    <dt className="opacity-70">Dimensions</dt>
                                    <dd>{integer(receipt.dimension)}</dd>
                                </div>
                            )}
                        </dl>
                        <p className="text-xs opacity-70">
                            This is the saved measurement. Baseline expiry limits reuse for new evaluations; it does not
                            reclassify this historical observation.
                        </p>
                        <ul aria-label="ML limitations" className="text-xs space-y-1">
                            {Array.isArray(receipt.limitations) &&
                                receipt.limitations.map((limit, index) => (
                                    <li key={index} className="break-words">
                                        {limit === "advisory_only"
                                            ? "Advisory only"
                                            : limit === "real_labeled_quality_unverified"
                                              ? "Quality on real labeled findings is unverified"
                                              : limit}
                                    </li>
                                ))}
                        </ul>
                    </>
                )}
            </div>
        </section>
    );
}
