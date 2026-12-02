import type { ControlTrends as Trends } from "@/types/trends";

// Formatting preserves unavailable statistics instead of displaying invented zeroes.
const ms = (value: number) => (Number.isFinite(value) ? `${value.toFixed(1)} ms` : "Unavailable");
const percent = (value: number) => (Number.isFinite(value) ? `${(value * 100).toFixed(1)}%` : "Unavailable");
export function ControlTrends({ trends }: { trends?: Trends }) {
    if (!trends) return null;
    return (
        <section
            aria-label="Control request trends"
            className="border border-base-300 rounded-box p-4 space-y-4 min-w-0"
        >
            <h2 className="font-semibold text-lg">Control request trends</h2>
            <p className="text-sm opacity-70">
                Statistical target health from existing control requests. These signals are not findings or confirmed
                vulnerabilities. Monitoring adds no traffic.
            </p>
            {!trends.enabled ? (
                <p role="status" className="text-sm">
                    Control trend monitoring is inactive.
                </p>
            ) : trends.method !== "ewma" ? (
                <p role="status" className="text-sm">
                    Unsupported trend method. Refresh after updating the interface.
                </p>
            ) : (
                <>
                    <p className="text-xs opacity-70">
                        EWMA · α {trends.alpha} · warmup {trends.warmup} samples · epoch {trends.epoch}. An engine
                        restart begins a fresh warmup; aggregate counters are retained.
                    </p>
                    <dl className="grid grid-cols-2 sm:grid-cols-3 lg:grid-cols-5 gap-3 text-sm">
                        {[
                            ["Observations", trends.observations],
                            ["Ignored observations", trends.ignored],
                            ["Dropped scopes", trends.dropped_scopes],
                            ["Statistical signals", trends.signals],
                            ["Recoveries", trends.recoveries],
                        ].map(([label, value]) => (
                            <div key={label}>
                                <dt className="opacity-70">{label}</dt>
                                <dd className="tabular-nums">{value}</dd>
                            </div>
                        ))}
                    </dl>
                    <p className="text-xs opacity-70">
                        Scope IDs are opaque digests. They do not reveal an endpoint or request values. Warmup and
                        unavailable scopes have no active health assessment.
                    </p>
                    {!trends.scopes?.length ? (
                        <p role="status" className="text-sm">
                            Waiting for control observations in this epoch.
                        </p>
                    ) : (
                        <div className="overflow-x-auto min-w-0 w-full">
                            <table className="table table-sm">
                                <thead>
                                    <tr>
                                        <th>Control scope</th>
                                        <th>Phase / samples</th>
                                        <th>Latency baseline</th>
                                        <th>Latency EWMA / limit</th>
                                        <th>Error baseline</th>
                                        <th>Error EWMA / limit</th>
                                        <th>State</th>
                                    </tr>
                                </thead>
                                <tbody>
                                    {trends.scopes.map((scope) => (
                                        <tr key={scope.scope}>
                                            <td className="font-mono text-xs" title={scope.scope}>
                                                {scope.scope.slice(0, 12)}…
                                            </td>
                                            <td className="whitespace-nowrap">
                                                {scope.phase} · {scope.samples}
                                                {scope.phase === "warming" ? `/${trends.warmup}` : ""}
                                            </td>
                                            <td className="whitespace-nowrap">
                                                {scope.phase === "monitoring" ? (
                                                    <>
                                                        {ms(scope.baseline_ms)}
                                                        <span className="block text-xs opacity-70">
                                                            σ {ms(scope.baseline_stddev_ms)}
                                                        </span>
                                                    </>
                                                ) : (
                                                    "Unavailable"
                                                )}
                                            </td>
                                            <td className="whitespace-nowrap">
                                                {scope.phase === "monitoring"
                                                    ? `${ms(scope.latency_ewma_ms)} / ${ms(scope.latency_limit_ms)}`
                                                    : "Unavailable"}
                                            </td>
                                            <td>
                                                {scope.phase === "monitoring"
                                                    ? percent(scope.baseline_error_rate)
                                                    : "Unavailable"}
                                            </td>
                                            <td className="whitespace-nowrap">
                                                {scope.phase === "monitoring"
                                                    ? `${percent(scope.error_ewma)} / ${percent(scope.error_limit)}`
                                                    : "Unavailable"}
                                            </td>
                                            <td>
                                                {scope.phase !== "monitoring" ? (
                                                    "No assessment"
                                                ) : scope.latency_active || scope.errors_active ? (
                                                    <div className="flex gap-1 flex-wrap">
                                                        {scope.latency_active && (
                                                            <span className="badge badge-warning badge-sm">
                                                                Latency signal
                                                            </span>
                                                        )}
                                                        {scope.errors_active && (
                                                            <span className="badge badge-warning badge-sm">
                                                                Error-rate signal
                                                            </span>
                                                        )}
                                                    </div>
                                                ) : (
                                                    "No active signal"
                                                )}
                                            </td>
                                        </tr>
                                    ))}
                                </tbody>
                            </table>
                        </div>
                    )}
                </>
            )}
        </section>
    );
}
