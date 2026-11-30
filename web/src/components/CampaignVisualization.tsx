import { useCampaignVisualization } from "@/hooks/visualization";
import type { CampaignVisualization as Snapshot } from "@/types/visualization";
import { RateChart, HistogramChart } from "./MetricCharts";
import { EndpointCoverage } from "./EndpointCoverage";
import { ActionError } from "./ActionError";

export function VisualizationSnapshot({ snapshot }: { snapshot?: Snapshot }) {
    if (!snapshot?.available)
        return (
            <p role="status" className="text-sm opacity-70">
                Visualization unavailable for this run. Older runs have no persisted measurements; unavailable values
                are not zero.
            </p>
        );
    if (snapshot.version !== 1)
        return (
            <p role="status" className="text-warning text-sm">
                Unsupported visualization version. Refresh after updating the interface.
            </p>
        );
    return (
        <div className="space-y-5">
            <p className="text-xs opacity-70">
                Latest run started: {new Date(snapshot.run_started_at).toLocaleString()} · Snapshot:{" "}
                {new Date(snapshot.updated_at).toLocaleString()}. Histograms accumulate across this run. Latency
                includes complete response reads only.
            </p>
            {snapshot.history_truncated && (
                <p role="status" className="text-warning text-sm">
                    History truncated: only the most recent persisted samples are shown.
                </p>
            )}
            <dl aria-label="Primary execution totals" className="grid grid-cols-2 lg:grid-cols-4 gap-3 text-sm">
                {[
                    ["Completed tests", snapshot.tests_total],
                    ["Primary requests", snapshot.requests_sent],
                    ["Findings", snapshot.findings_total],
                    ["Request errors", snapshot.request_errors],
                ].map(([label, value]) => (
                    <div key={label} className="rounded-box bg-base-200 p-3">
                        <dt className="opacity-70">{label}</dt>
                        <dd className="text-xl tabular-nums">{value}</dd>
                    </div>
                ))}
            </dl>
            <div className="grid lg:grid-cols-2 gap-4">
                <RateChart
                    title="Tests/sec"
                    points={(snapshot.points ?? []).map((point) => ({
                        at: point.at,
                        value: point.interval_seconds > 0 ? point.tests_per_sec : null,
                    }))}
                />
                <RateChart
                    title="Findings/sec"
                    points={(snapshot.points ?? []).map((point) => ({
                        at: point.at,
                        value: point.interval_seconds > 0 ? point.findings_per_sec : null,
                    }))}
                />
                <HistogramChart
                    title="Latency distribution"
                    bins={(snapshot.latency ?? []).map((bin) => ({ label: bin.label, count: bin.count }))}
                />
                <HistogramChart
                    title="HTTP status distribution"
                    bins={(snapshot.status_codes ?? []).map((bin) => ({ label: String(bin.status), count: bin.count }))}
                />
            </div>
            <p className="text-xs opacity-70">
                Latency samples: {snapshot.latency_samples}.{" "}
                {snapshot.latency_samples > 0
                    ? `Mean complete-read latency: ${(snapshot.latency_sum_ms / snapshot.latency_samples).toFixed(1)} ms.`
                    : "Mean latency unavailable: no complete response reads."}{" "}
                HTTP status counts use received response headers, including failed or truncated body reads. Failures
                without response headers have no HTTP status.
            </p>
            <EndpointCoverage endpoints={snapshot.endpoints ?? []} truncated={snapshot.endpoints_truncated} />
        </div>
    );
}

export function CampaignVisualization({
    campaignId,
    live = false,
    connected = false,
}: {
    campaignId: string;
    live?: boolean;
    connected?: boolean;
}) {
    const query = useCampaignVisualization(campaignId, live && !connected ? 5000 : false);
    return (
        <section aria-label="Campaign visualization" className="space-y-3">
            <div className="flex justify-between items-center">
                <h2 className="font-semibold text-lg">Run visualization</h2>
                <button
                    type="button"
                    className="btn btn-ghost btn-xs"
                    onClick={() => {
                        void query.refetch();
                    }}
                    disabled={query.isFetching}
                >
                    Refresh visualization
                </button>
            </div>
            {query.isLoading && <p role="status">Loading persisted visualization…</p>}
            <ActionError error={query.error} action="Could not load visualization" />
            {query.data && <VisualizationSnapshot snapshot={query.data.visualization} />}
        </section>
    );
}
