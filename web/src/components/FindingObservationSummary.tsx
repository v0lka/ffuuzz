import type { EvidenceSample, Finding, FindingEvidence } from "@/types/api";
import { formatMutationType } from "@/utils/formatting";

// Summarize the saved observations without promoting historical responses to live controls.
export function FindingObservationSummary({
    evidence,
    finding,
}: {
    evidence: FindingEvidence;
    finding?: Pick<Finding, "mutation_type" | "minimized">;
}) {
    const measured = (sample: EvidenceSample) =>
        ((sample.outcome === "response" || sample.outcome === "server_error") && (sample.status ?? 0) > 0) ||
        sample.outcome === "timeout" ||
        sample.outcome === "transport_error";
    const controls = evidence.samples?.filter((sample) => sample.role.includes("control") && measured(sample)) ?? [];
    const candidates = evidence.samples?.filter((sample) => sample.role === "candidate" && measured(sample)) ?? [];
    const response = evidence.candidate_response;
    return (
        <section aria-label="Observation summary" className="space-y-3">
            <h3 className="font-semibold">What was observed</h3>
            <dl className="grid sm:grid-cols-3 gap-3 text-sm">
                <div className="border-l-2 border-base-300 pl-3">
                    <dt className="text-xs opacity-70">Mutation</dt>
                    <dd>{finding?.mutation_type ? formatMutationType(finding.mutation_type) : "Not recorded"}</dd>
                </div>
                <div className="border-l-2 border-base-300 pl-3">
                    <dt className="text-xs opacity-70">Saved candidate response</dt>
                    <dd>
                        {response
                            ? `HTTP ${response.status > 0 ? response.status : "unavailable"} · ${response.duration_ms} ms`
                            : "Unavailable for this saved case"}
                    </dd>
                </div>
                <div className="border-l-2 border-base-300 pl-3">
                    <dt className="text-xs opacity-70">Recorded live measurements</dt>
                    <dd>
                        {controls.length} control · {candidates.length} candidate
                    </dd>
                </div>
            </dl>
            {evidence.state === "insufficient_evidence" && (
                <p role="status" className="text-warning text-sm">
                    The available observations are insufficient for analysis.
                </p>
            )}
            {!controls.length && (
                <p className="text-warning text-sm">
                    No live control measurements are available. A historical response is not a current baseline.
                </p>
            )}
            {!candidates.length && (
                <p className="text-sm opacity-75">
                    No live candidate measurements are available; response changes are not inferred.
                </p>
            )}
            {finding?.minimized && (
                <p className="text-xs opacity-75">
                    This saved case was minimized. Original and minimized observations retain their own sources and must
                    not be treated as the same request.
                </p>
            )}
            <section aria-label="Evidence limitations" className="space-y-1">
                <h3 className="font-semibold text-sm">Evidence limitations</h3>
                {evidence.limitations?.length ? (
                    <ul className="list-disc pl-5 text-xs space-y-1">
                        {evidence.limitations.map((limitation, index) => (
                            <li key={`${limitation}:${index}`} className="break-words">
                                {limitation}
                            </li>
                        ))}
                    </ul>
                ) : (
                    <p className="text-xs opacity-70">No additional limitations reported. Values remain redacted.</p>
                )}
            </section>
        </section>
    );
}
