import type { ReproductionResult as Measurements } from "@/types/control-api.generated";

const roles: Record<string, string> = {
    control_before: "Control before",
    candidate: "Candidate",
    control_after: "Control after",
};
const outcomes: Record<string, string> = {
    response: "Response received",
    server_error: "Server error response",
    timeout: "Timed out",
    transport_error: "Transport failed",
    cancelled: "Canceled",
    unreached: "Not reached",
    unknown: "Unknown",
};
const verdicts: Record<string, string> = {
    confirmed: "Criterion reproduced",
    not_reproduced: "Criterion not reproduced",
    baseline_server_error: "Server error also observed in controls",
    unstable_control: "Controls were not comparable",
    incomplete: "Comparison incomplete",
    invalid_input: "Replay input unavailable",
    comparison_limit: "Comparison limit reached",
};

// Terminal status describes this attempt, independently of the formal finding status.
export function ReproductionResult({
    status,
    attemptId,
    result,
}: {
    status?: string;
    attemptId?: string;
    result?: Measurements;
}) {
    const pending = status === "ENQUEUED" || status === "RUNNING";
    if (!result && status !== "INCONCLUSIVE" && !pending) return null;
    return (
        <section
            aria-label="Last reproduction attempt"
            className="border border-base-300 rounded-box p-4 space-y-3 min-w-0"
        >
            <h3 className="font-semibold">Last reproduction attempt</h3>
            {pending ? (
                <p role="status" className="text-sm">
                    A new reproduction attempt is in progress. Its measurements will appear when it finishes.
                </p>
            ) : (
                <>
                    {status === "INCONCLUSIVE" && (
                        <p role="status" className="text-sm text-warning">
                            Inconclusive: there were not enough comparable control observations to reach a conclusion.
                            This does not mean the finding failed to reproduce.
                        </p>
                    )}
                    {attemptId && <p className="font-mono text-xs break-all">Attempt: {attemptId}</p>}
                    {result ? (
                        <>
                            <p className="text-sm">{verdicts[result.verdict] ?? "Replay outcome unavailable"}</p>
                            {result.error_code && (
                                <p className="text-sm text-warning">
                                    {result.error_code === "STATISTICS_UNAVAILABLE"
                                        ? "The attempt's measurements could not be saved completely."
                                        : "The reproduction attempt could not be completed."}
                                </p>
                            )}
                            <dl className="flex flex-wrap gap-5 text-sm">
                                {[
                                    ["Requested comparisons", result.runs],
                                    ["Completed comparisons", result.completed_runs],
                                    ["Matched comparisons", result.matched_runs],
                                    ["Healthy control observations", result.healthy_controls],
                                ].map(([label, value]) => (
                                    <div key={label}>
                                        <dt className="text-xs opacity-70">{label}</dt>
                                        <dd className="font-semibold tabular-nums">{value}</dd>
                                    </div>
                                ))}
                            </dl>
                            <p className="text-xs opacity-70">
                                Measurements belong to this manual attempt. They are separate from the main campaign-run
                                counters.
                            </p>
                            {result.samples?.length ? (
                                <div className="overflow-x-auto">
                                    <table className="table table-sm" aria-label="Last reproduction measurements">
                                        <thead>
                                            <tr>
                                                <th>Comparison</th>
                                                <th>Role</th>
                                                <th>Outcome</th>
                                                <th>HTTP status</th>
                                                <th>Observed time</th>
                                                <th>Response fingerprint</th>
                                                <th>Matched</th>
                                            </tr>
                                        </thead>
                                        <tbody>
                                            {result.samples.slice(0, 60).map((sample, index) => (
                                                <tr key={`${sample.run}:${sample.role}:${index}`}>
                                                    <td>{sample.run}</td>
                                                    <td>{roles[sample.role] ?? "Other observation"}</td>
                                                    <td>{outcomes[sample.outcome] ?? "Other outcome"}</td>
                                                    <td>{sample.http_status || "Not received"}</td>
                                                    <td>{sample.observed_ms} ms</td>
                                                    <td>
                                                        {sample.body_sha256 ? (
                                                            <code title={sample.body_sha256}>
                                                                {sample.body_sha256.slice(0, 12)}…
                                                            </code>
                                                        ) : (
                                                            "Not captured"
                                                        )}
                                                    </td>
                                                    <td>
                                                        {sample.matched === undefined
                                                            ? "Not recorded"
                                                            : sample.matched
                                                              ? "Yes"
                                                              : "No"}
                                                    </td>
                                                </tr>
                                            ))}
                                        </tbody>
                                    </table>
                                </div>
                            ) : (
                                <p className="text-sm opacity-70">
                                    No individual measurements were recorded for this attempt.
                                </p>
                            )}
                        </>
                    ) : (
                        <p className="text-sm opacity-70">No measurements are available for this attempt.</p>
                    )}
                </>
            )}
        </section>
    );
}
