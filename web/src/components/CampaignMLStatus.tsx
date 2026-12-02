import type { MLExecutionStats } from "@/types/ml";
import { mlAdvisory, mlReasonLabel, mlStateLabel } from "@/utils/ml";

const count = (value: unknown) =>
    typeof value === "number" && Number.isSafeInteger(value) && value >= 0 ? value.toLocaleString() : "Unavailable";

// Counters describe the saved execution snapshot; a skipped evaluation is not a healthy score.
export function CampaignMLStatus({ stats }: { stats?: MLExecutionStats }) {
    if (!stats?.enabled) return null;
    return (
        <section aria-label="ML detector status" className="card bg-base-200 min-w-0">
            <div className="card-body p-4 space-y-3 text-sm">
                <h3 className="font-semibold">ML detector observations</h3>
                <p className="text-xs opacity-70">
                    {mlAdvisory} Counters cover evaluated responses only. A skipped or unavailable evaluation provides
                    no score.
                </p>
                <p>
                    Control requests: {count(stats.control_requests)} · Baseline cache hits: {count(stats.cache_hits)} ·
                    Baseline fits: {count(stats.fits)}
                </p>
                <div className="grid md:grid-cols-2 gap-3">
                    {(["isolation_forest", "embeddings"] as const).map((detector) => {
                        const d = stats[detector];
                        return (
                            <div key={detector} className="border border-base-300 rounded-box p-3 space-y-2 min-w-0">
                                <h4 className="font-semibold">
                                    {detector === "isolation_forest" ? "Isolation Forest" : "Embeddings"}
                                </h4>
                                {!d ? (
                                    <p>No detector statistics available.</p>
                                ) : (
                                    <>
                                        <p>
                                            Latest state: <strong>{mlStateLabel(d.last_state)}</strong>
                                        </p>
                                        {d.last_state !== "ready" && d.last_reason_code && (
                                            <p className="text-xs break-words">{mlReasonLabel(d.last_reason_code)}</p>
                                        )}
                                        <p>
                                            Evaluated responses: {count(d.evaluated)} · Anomalies among evaluated
                                            responses: {count(d.anomalies)}
                                        </p>
                                        <ul aria-label={`${detector} state counts`} className="text-xs space-y-1">
                                            {Object.entries(d.states ?? {})
                                                .sort(([a], [b]) => a.localeCompare(b))
                                                .map(([state, n]) => (
                                                    <li key={state} className="break-words">
                                                        {mlStateLabel(state)}: {count(n)}
                                                    </li>
                                                ))}
                                        </ul>
                                    </>
                                )}
                            </div>
                        );
                    })}
                </div>
            </div>
        </section>
    );
}
