import type { FindingAnalysisAttempt } from "@/types/assessment";
import { rootCauseCategoryLabels, type LLMRootCause } from "@/types/rootCause";

type Provenance = Pick<FindingAnalysisAttempt, "id" | "evidence_schema_version" | "input_sha256">;
const limitationLabels: Record<string, string> = {
    advisory_only: "This is advisory model output.",
    not_causal_proof: "The observations do not prove a cause.",
    diagnostic_markers_may_be_reflected: "Diagnostic markers may be reflected input rather than an internal error.",
    raw_error_text_omitted: "Raw error text was omitted from the analysis input.",
    live_controls_missing: "Live control observations are missing.",
    live_control_full_bodies_unavailable: "Complete live control response bodies are unavailable.",
    diagnostic_capture_incomplete: "The diagnostic capture is incomplete.",
    control_shares_diagnostic: "The same diagnostic marker also occurs in a control response.",
    request_was_minimized: "The request was minimized after the original observation.",
    sample_limit: "Only a bounded set of observations was available.",
};

// Reject hidden control characters without rewriting the saved model's text.
const plainText = (value: unknown): value is string =>
    typeof value === "string" && !/[\u0000-\u0008\u000B\u000C\u000E-\u001F\u007F-\u009F]/u.test(value);

// Invalid or unsupported advice cannot hide the rest of a saved assessment.
function validRootCause(value: unknown): value is LLMRootCause {
    if (!value || typeof value !== "object" || Array.isArray(value)) return false;
    const row = value as LLMRootCause;
    return (
        row.schema_version === 1 &&
        row.advisory === true &&
        ["hypothesis", "insufficient_evidence"].includes(row.state) &&
        typeof row.category === "string" &&
        Object.prototype.hasOwnProperty.call(rootCauseCategoryLabels, row.category) &&
        Number.isFinite(row.confidence) &&
        row.confidence >= 0 &&
        row.confidence <= 1 &&
        plainText(row.summary) &&
        row.summary.trim().length > 0 &&
        new TextEncoder().encode(row.summary).length <= 2048 &&
        Array.isArray(row.evidence) &&
        row.evidence.length <= 8 &&
        row.evidence.every((item) => item && plainText(item.source) && plainText(item.marker)) &&
        Array.isArray(row.limitations) &&
        row.limitations.every(plainText) &&
        (row.category === "unknown"
            ? row.confidence === 0 && row.evidence.length === 0 && row.state === "insufficient_evidence"
            : row.state === "hypothesis" && row.confidence > 0 && row.evidence.length > 0)
    );
}

// References are inert snapshot coordinates, never links or current finding evidence.
export function RootCauseAssessment({ value, provenance }: { value?: unknown; provenance?: Provenance }) {
    if (value === undefined)
        return (
            <section
                aria-label="Advisory root cause"
                className="border border-base-300 rounded-box p-3 space-y-2 min-w-0"
            >
                <h4 className="font-semibold">Possible root cause</h4>
                <p className="text-xs opacity-70">
                    Structured root-cause advice was not recorded in this saved analysis. No conclusion about the cause
                    can be drawn from the missing field.
                </p>
            </section>
        );
    if (!validRootCause(value))
        return (
            <section
                aria-label="Advisory root cause"
                className="border border-base-300 rounded-box p-3 space-y-2 min-w-0"
            >
                <h4 className="font-semibold">Possible root cause</h4>
                <p role="status" className="text-xs text-warning">
                    Structured root-cause data is invalid or unsupported. No causal conclusion can be drawn from this
                    block; the rest of the saved assessment is shown separately.
                </p>
            </section>
        );
    const hasSnapshot =
        !!provenance && provenance.evidence_schema_version > 0 && /^[a-f\d]{64}$/i.test(provenance.input_sha256);
    return (
        <section aria-label="Advisory root cause" className="border border-base-300 rounded-box p-3 space-y-3 min-w-0">
            <div className="flex gap-2 items-center flex-wrap">
                <h4 className="font-semibold">Possible root cause</h4>
                <span className="badge badge-outline h-auto">
                    {value.state === "hypothesis" ? "Unverified hypothesis" : "Insufficient evidence"}
                </span>
            </div>
            <p>
                Category: <strong>{rootCauseCategoryLabels[value.category]}</strong>
            </p>
            <p>Root-cause model confidence (self-reported): {(value.confidence * 100).toFixed(0)}%</p>
            <p className="text-xs opacity-70">
                Advisory only. This confidence is not a verified probability that the hypothesis is the cause. It is
                separate from vulnerability confidence, formal severity and human review.
            </p>
            {value.category === "unknown" && (
                <p className="text-xs opacity-70">
                    Unknown leaves the cause unresolved. Zero confidence records the lack of a supported hypothesis.
                </p>
            )}
            <p className="whitespace-pre-wrap break-words [overflow-wrap:anywhere]">{value.summary}</p>
            <section aria-label="Root-cause evidence references" className="space-y-2 min-w-0">
                <h5 className="font-semibold text-xs">Diagnostic references</h5>
                <p className="text-xs opacity-70">
                    A diagnostic marker is an observation, not proof of causation. References describe the input used
                    for this saved analysis; today's finding evidence may differ.
                </p>
                {value.evidence.length ? (
                    <ol className="space-y-2">
                        {value.evidence.map((item, index) => (
                            <li key={index} className="text-xs space-y-1">
                                <p>
                                    Source: <code className="whitespace-pre-wrap break-all">{item.source}</code>
                                </p>
                                <p>
                                    Marker: <code className="whitespace-pre-wrap break-all">{item.marker}</code>
                                </p>
                            </li>
                        ))}
                    </ol>
                ) : (
                    <p className="text-xs opacity-70">No supporting diagnostic references were recorded.</p>
                )}
                {provenance && (
                    <p className="text-xs break-all">
                        Analysis attempt: <code>{provenance.id}</code>
                    </p>
                )}
                {hasSnapshot ? (
                    <>
                        <p className="text-xs break-all">
                            Saved input SHA-256: <code>{provenance.input_sha256}</code> · Evidence schema:{" "}
                            {provenance.evidence_schema_version}
                        </p>
                        <p className="text-xs opacity-70">
                            Use View saved input below this assessment to inspect this attempt's snapshot. Loading it
                            starts no model request.
                        </p>
                    </>
                ) : (
                    <p className="text-xs opacity-70">
                        {provenance
                            ? "No reproducible input snapshot is recorded for this attempt."
                            : "A matching attempt receipt is needed to inspect the saved input. Load analysis history to check its provenance."}
                    </p>
                )}
            </section>
            <section aria-label="Root-cause limitations" className="space-y-2">
                <h5 className="font-semibold text-xs">Limitations</h5>
                {value.limitations.length ? (
                    <ul className="list-disc pl-4 space-y-1 text-xs">
                        {value.limitations.map((limitation, index) => (
                            <li key={index} className="whitespace-pre-wrap break-words [overflow-wrap:anywhere]">
                                {Object.prototype.hasOwnProperty.call(limitationLabels, limitation)
                                    ? limitationLabels[limitation]
                                    : limitation}
                            </li>
                        ))}
                    </ul>
                ) : (
                    <p className="text-xs opacity-70">
                        No additional limitations were recorded. This does not establish a cause.
                    </p>
                )}
            </section>
        </section>
    );
}
