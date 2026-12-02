import { readPollInterval } from "@/hooks/polling";
import { useMemo, useState } from "react";
import { Link, useSearchParams } from "react-router-dom";
import { useQueries } from "@tanstack/react-query";
import { useCampaignChoices, queryKeys } from "@/hooks/queries";
import { getCampaignVisualization } from "@/api/visualization";
import { endpointKey } from "@/utils/visualization";
import { ActionError } from "@/components/ActionError";

export default function CampaignComparePage() {
    const choices = useCampaignChoices();
    const [params, setParams] = useSearchParams();
    const ids = [...new Set(params.getAll("id"))].filter(Boolean).slice(0, 4);
    const [sharedOnly, setSharedOnly] = useState(true);
    const campaigns = choices.data?.pages.flat() ?? [];
    const queries = useQueries({
        queries: ids.map((id) => ({
            queryKey: queryKeys.campaigns.visualization(id),
            queryFn: ({ signal }: { signal: AbortSignal }) => getCampaignVisualization(id, signal),
            enabled: ids.length >= 2,
            refetchInterval: (query: { state: { status: string } }) => readPollInterval(query, 5000),
        })),
    });
    const snapshots = queries.map((query) => query.data?.visualization);
    const maps = snapshots.map((snapshot) =>
        snapshot?.available && snapshot.version === 1
            ? new Map((snapshot.endpoints ?? []).map((endpoint) => [endpointKey(endpoint), endpoint]))
            : undefined,
    );
    const keys = [...new Set(maps.flatMap((map) => [...(map?.keys() ?? [])]))]
        .filter((key) => !sharedOnly || maps.every((map) => map?.has(key)))
        .sort();
    const names = useMemo(() => new Map(campaigns.map((campaign) => [campaign.id, campaign.name])), [campaigns]);
    const toggle = (id: string) => {
        const selected = ids.includes(id) ? ids.filter((value) => value !== id) : ids.length < 4 ? [...ids, id] : ids;
        const next = new URLSearchParams();
        selected.forEach((value) => next.append("id", value));
        setParams(next);
    };
    return (
        <div className="min-w-0 space-y-6">
            <header className="ff-page-header">
                <div className="min-w-0">
                    <p className="ff-page-eyebrow">02 / COMPARE · HTTP</p>
                    <h1 className="text-2xl font-bold">Compare campaigns</h1>
                    <p className="ff-page-intro">
                        Select 2–4 campaigns to compare their latest runs and retained endpoint coverage.
                    </p>
                </div>
                <Link className="btn btn-sm" to="/campaigns">
                    Back to campaigns
                </Link>
            </header>
            <div className="ff-comparison-layout">
                <fieldset className="ff-comparison-picker border border-base-300 rounded-box p-4 space-y-3 min-w-0">
                    <legend className="text-sm font-semibold">Campaigns ({ids.length}/4 selected)</legend>
                    {choices.isLoading && <p role="status">Loading campaigns…</p>}
                    <ActionError error={choices.error} action="Could not load campaign choices" />
                    {choices.error && (
                        <button
                            className="btn btn-sm"
                            onClick={() => {
                                void choices.refetch();
                            }}
                        >
                            Retry campaign choices
                        </button>
                    )}
                    {!choices.isLoading && !campaigns.length && !choices.error && <p>No campaigns available.</p>}
                    <div className="max-h-96 overflow-auto space-y-2">
                        {campaigns.map((campaign) => (
                            <label
                                key={campaign.id}
                                className={`flex gap-3 items-start text-sm border rounded-box p-3 cursor-pointer ${ids.includes(campaign.id) ? "border-primary bg-base-200" : "border-base-300"}`}
                            >
                                <input
                                    type="checkbox"
                                    className="checkbox checkbox-sm shrink-0"
                                    aria-label={`${campaign.name} ${campaign.id}`}
                                    checked={ids.includes(campaign.id)}
                                    disabled={!ids.includes(campaign.id) && ids.length >= 4}
                                    onChange={() => toggle(campaign.id)}
                                />
                                <span className="min-w-0 break-words">
                                    {campaign.name}{" "}
                                    <span className="block text-xs opacity-60 mt-1">
                                        {campaign.status} · {campaign.id.slice(0, 8)}
                                    </span>
                                </span>
                            </label>
                        ))}
                    </div>
                    {choices.hasNextPage && (
                        <button
                            className="btn btn-sm"
                            disabled={choices.isFetchingNextPage}
                            onClick={() => {
                                void choices.fetchNextPage();
                            }}
                        >
                            Load more campaigns
                        </button>
                    )}
                </fieldset>
                <div className="min-w-0 space-y-5">
                    <p className="text-sm opacity-70 border-l-2 border-base-300 pl-3">
                        Endpoint identity is normalized method and path, across their latest runs. Matching paths do not
                        establish comparable targets or settings. Counts are absolute and run durations may differ.
                        Controls and manual reproductions are excluded.
                    </p>
                    {ids.length < 2 ? (
                        <div className="ff-overview-panel">
                            <p className="ff-page-eyebrow">CHOOSE CAMPAIGNS</p>
                            <p role="status" className="text-sm">
                                Select at least two campaigns to compare.
                            </p>
                        </div>
                    ) : (
                        <>
                            <div className="flex items-center justify-between flex-wrap gap-3">
                                <label className="text-sm flex items-center gap-2">
                                    <input
                                        className="checkbox checkbox-sm"
                                        type="checkbox"
                                        checked={sharedOnly}
                                        onChange={(event) => setSharedOnly(event.target.checked)}
                                    />
                                    Shared endpoints only
                                </label>
                                <button
                                    className="btn btn-sm"
                                    disabled={queries.some((query) => query.isFetching)}
                                    onClick={() => {
                                        queries.forEach((query) => {
                                            void query.refetch();
                                        });
                                    }}
                                >
                                    Refresh comparison
                                </button>
                            </div>
                            <div className="grid sm:grid-cols-2 2xl:grid-cols-4 gap-3 min-w-0">
                                {ids.map((id, index) => {
                                    const query = queries[index]!,
                                        snapshot = snapshots[index];
                                    return (
                                        <section
                                            key={id}
                                            aria-label={`Comparison ${names.get(id) ?? id}`}
                                            className="ff-overview-panel text-sm space-y-3"
                                        >
                                            <header className="flex items-start justify-between flex-wrap gap-2">
                                                <Link
                                                    className="link link-primary font-semibold break-words min-w-0 flex-1 basis-48"
                                                    to={`/campaigns/${id}`}
                                                >
                                                    {names.get(id) ?? id}
                                                </Link>
                                                {snapshot?.available && snapshot.version === 1 && (
                                                    <span className="badge badge-outline badge-sm">
                                                        {query.data?.status}
                                                    </span>
                                                )}
                                            </header>
                                            {query.isLoading && <p role="status">Loading snapshot…</p>}
                                            <ActionError
                                                error={query.error}
                                                action="Could not load comparison snapshot"
                                            />
                                            {query.error && (
                                                <button
                                                    className="btn btn-xs"
                                                    onClick={() => {
                                                        void query.refetch();
                                                    }}
                                                >
                                                    Retry snapshot
                                                </button>
                                            )}
                                            {snapshot &&
                                                (!snapshot.available ? (
                                                    <p>Visualization unavailable for this run.</p>
                                                ) : snapshot.version !== 1 ? (
                                                    <p>Unsupported visualization version.</p>
                                                ) : (
                                                    <>
                                                        <p className="text-xs opacity-70">
                                                            Run: {new Date(snapshot.run_started_at).toLocaleString()}
                                                        </p>
                                                        <dl className="ff-comparison-totals text-sm">
                                                            <div>
                                                                <dt>Primary requests</dt>
                                                                <dd>{snapshot.requests_sent}</dd>
                                                            </div>
                                                            <div>
                                                                <dt>Completed tests</dt>
                                                                <dd>{snapshot.tests_total}</dd>
                                                            </div>
                                                            <div>
                                                                <dt>Findings</dt>
                                                                <dd>{snapshot.findings_total}</dd>
                                                            </div>
                                                            <div>
                                                                <dt>Request errors</dt>
                                                                <dd>{snapshot.request_errors}</dd>
                                                            </div>
                                                        </dl>
                                                        <p className="text-xs">
                                                            Mean latency:{" "}
                                                            {snapshot.latency_samples > 0
                                                                ? `${(snapshot.latency_sum_ms / snapshot.latency_samples).toFixed(1)} ms (${snapshot.latency_samples} complete reads)`
                                                                : "Unavailable"}
                                                        </p>
                                                        {(snapshot.history_truncated ||
                                                            snapshot.endpoints_truncated) && (
                                                            <p className="text-warning text-xs">
                                                                {snapshot.history_truncated && "History truncated. "}
                                                                {snapshot.endpoints_truncated &&
                                                                    "Endpoint coverage truncated. "}
                                                                Comparison uses retained data.
                                                            </p>
                                                        )}
                                                    </>
                                                ))}
                                        </section>
                                    );
                                })}
                            </div>
                            {!keys.length ? (
                                <p role="status">
                                    {sharedOnly
                                        ? "No shared endpoints in the available retained snapshots."
                                        : "No endpoints in the available retained snapshots."}
                                </p>
                            ) : (
                                <section aria-label="Endpoint coverage comparison" className="min-w-0 space-y-3">
                                    <h2 className="font-semibold text-lg">Endpoint coverage</h2>
                                    <div className="overflow-auto border border-base-300 rounded-box">
                                        <table className="table table-sm" aria-label="Campaign endpoint comparison">
                                            <thead>
                                                <tr>
                                                    <th>Endpoint</th>
                                                    {ids.map((id) => (
                                                        <th key={id} className="min-w-44 break-words max-w-64">
                                                            {names.get(id) ?? id}
                                                        </th>
                                                    ))}
                                                </tr>
                                            </thead>
                                            <tbody>
                                                {keys.map((key) => (
                                                    <tr key={key}>
                                                        <th
                                                            scope="row"
                                                            className="font-mono break-all min-w-44 normal-case tracking-normal text-xs"
                                                        >
                                                            {key}
                                                        </th>
                                                        {maps.map((map, index) => {
                                                            const endpoint = map?.get(key);
                                                            return (
                                                                <td
                                                                    key={ids[index]}
                                                                    className={
                                                                        endpoint?.findings ? "bg-warning/10" : ""
                                                                    }
                                                                >
                                                                    {endpoint ? (
                                                                        <dl className="text-xs grid grid-cols-[minmax(0,1fr)_auto] gap-x-2">
                                                                            <dt>Primary requests</dt>
                                                                            <dd>{endpoint.requests_sent}</dd>
                                                                            <dt>Mutated requests</dt>
                                                                            <dd>{endpoint.mutations_applied}</dd>
                                                                            <dt>Findings</dt>
                                                                            <dd>{endpoint.findings}</dd>
                                                                            <dt>Errors</dt>
                                                                            <dd>{endpoint.errors}</dd>
                                                                        </dl>
                                                                    ) : (
                                                                        <span className="text-xs opacity-70">
                                                                            {!map
                                                                                ? "Unavailable"
                                                                                : "Not present in retained coverage"}
                                                                        </span>
                                                                    )}
                                                                </td>
                                                            );
                                                        })}
                                                    </tr>
                                                ))}
                                            </tbody>
                                        </table>
                                    </div>
                                </section>
                            )}
                            <p className="text-xs opacity-70">
                                Missing endpoints are not assigned zero. A measured zero may be an unsent endpoint in
                                the run's seed inventory. Truncated snapshots do not describe full coverage.
                            </p>
                        </>
                    )}
                </div>
            </div>
        </div>
    );
}
