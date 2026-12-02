import { useState } from "react";
import { Link } from "react-router-dom";
import { useResponseClusterItems, useResponseClusterRun } from "@/hooks/responseClusters";
import { ActionError } from "./ActionError";
import { Pagination } from "./Pagination";
import { formatDateTime } from "./TimeAgo";

const limitations = new Map(
    Object.entries({
        findings_only_cohort:
            "The cohort contains findings from this campaign only, rather than a sample of normal traffic.",
        rarity_is_not_vulnerability: "Rarity within this cohort does not establish a vulnerability.",
        raw_terms_not_retained:
            "Raw response bodies, vocabulary, URLs and examples are not retained in cluster results.",
        real_labeled_quality_unverified: "Clustering quality has not been verified against real labeled data.",
        vocabulary_limit: "The vocabulary limit was reached; some terms were omitted.",
        iteration_limit: "The iteration limit was reached; convergence is not guaranteed.",
        excluded_observations: "Some selected findings were excluded; inspect item states and reasons.",
    }),
);

// Show immutable provenance alongside advisory groups, including group and distance zero.
export function ResponseClusterDetail({ id, campaignId }: { id: string; campaignId: string }) {
    const query = useResponseClusterRun(id);
    const run = query.data?.campaign_id === campaignId ? query.data : undefined;
    const [offset, setOffset] = useState(0);
    const items = useResponseClusterItems(run ? id : "", offset);
    const invalidMembership =
        !!run &&
        items.data?.some(
            (item) =>
                item.cluster_id !== undefined && !run.clusters.some((group) => group.cluster_id === item.cluster_id),
        );
    return (
        <section aria-label="Selected response cluster run" className="space-y-4 min-w-0">
            {query.isLoading && <p role="status">Loading saved cluster run…</p>}
            <ActionError error={query.error} action="Could not read selected cluster run" />
            {query.data && !run && (
                <p role="alert" className="text-error">
                    This cluster run belongs to another campaign. Choose a run from this campaign's history.
                </p>
            )}
            <button
                className="btn btn-ghost btn-sm"
                disabled={query.isFetching}
                onClick={() => {
                    void query.refetch();
                }}
            >
                Refresh selected cluster run
            </button>
            {run && (
                <>
                    <div className="flex gap-2 flex-wrap items-center">
                        <h3 className="font-semibold">
                            {run.status === "completed" ? "Completed" : "Insufficient data"}
                        </h3>
                        <code className="text-xs break-all">{run.run_id}</code>
                    </div>
                    {run.status === "insufficient_data" && (
                        <p role="status" className="text-sm text-warning">
                            No usable grouping was produced. A run needs at least three usable responses and two
                            distinguishable text patterns. Review the saved item reasons.
                        </p>
                    )}
                    <dl className="grid grid-cols-2 sm:grid-cols-3 gap-3 text-sm">
                        {(["selected", "clustered", "excluded"] as const).map((name) => (
                            <div key={name}>
                                <dt className="capitalize opacity-70">{name}</dt>
                                <dd className="font-semibold" data-testid={`cluster-count-${name}`}>
                                    {run[name]}
                                </dd>
                            </div>
                        ))}
                    </dl>
                    <section aria-label="Response cluster groups" className="space-y-3">
                        <h4 className="font-semibold text-sm">Groups</h4>
                        {run.clusters.length ? (
                            <ul className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                                {run.clusters.map((group) => (
                                    <li
                                        key={group.cluster_id}
                                        className="border border-base-300 rounded-box p-3 space-y-2"
                                    >
                                        <p className="text-sm font-semibold">Group {group.cluster_id}</p>
                                        <p className="text-sm">
                                            {group.size} findings ·{" "}
                                            {(group.share * 100).toLocaleString(undefined, {
                                                maximumFractionDigits: 2,
                                            })}
                                            % share
                                        </p>
                                        <progress
                                            className="progress progress-primary w-full"
                                            aria-label={`Group ${group.cluster_id} share`}
                                            value={group.share}
                                            max={1}
                                        />
                                    </li>
                                ))}
                            </ul>
                        ) : (
                            <p className="text-sm">No groups saved for this run.</p>
                        )}
                    </section>
                    <section aria-label="Cluster run limitations" className="space-y-2">
                        <h4 className="font-semibold text-sm">Limitations</h4>
                        <ul className="list-disc pl-5 space-y-2 text-sm">
                            {run.limitations.map((code, index) => (
                                <li key={`${code}:${index}`}>
                                    {limitations.get(code) ?? "Additional saved limitation."}{" "}
                                    <code className="text-xs break-all">{code}</code>
                                </li>
                            ))}
                        </ul>
                    </section>
                    <details className="border border-base-300 rounded-box p-3 min-w-0">
                        <summary className="cursor-pointer text-sm font-semibold">Run provenance and limits</summary>
                        <dl className="text-xs space-y-2 pt-3 break-words">
                            <div>
                                <dt className="inline opacity-70">Created: </dt>
                                <dd className="inline">{formatDateTime(run.created_at)}</dd>
                            </div>
                            <div>
                                <dt className="inline opacity-70">Requested / effective clusters: </dt>
                                <dd className="inline">
                                    {run.requested_clusters} / {run.effective_clusters}
                                </dd>
                            </div>
                            <div>
                                <dt className="inline opacity-70">Seed: </dt>
                                <dd className="inline">{run.seed}</dd>
                            </div>
                            <div>
                                <dt className="inline opacity-70">Iterations: </dt>
                                <dd className="inline">{run.iterations}</dd>
                            </div>
                            <div>
                                <dt className="inline opacity-70">Schema: </dt>
                                <dd className="inline">{run.schema_version}</dd>
                            </div>
                            <div>
                                <dt className="inline opacity-70">Algorithm: </dt>
                                <dd className="inline">{run.algorithm_version}</dd>
                            </div>
                            <div>
                                <dt className="inline opacity-70">Tokenizer: </dt>
                                <dd className="inline">{run.tokenizer_version}</dd>
                            </div>
                            <div>
                                <dt className="inline opacity-70">Source kind: </dt>
                                <dd className="inline">{run.source_kind}</dd>
                            </div>
                            <div className="break-all">
                                <dt className="inline opacity-70">Input SHA-256: </dt>
                                <dd className="inline font-mono">{run.input_sha256}</dd>
                            </div>
                            <div>
                                <dt className="inline opacity-70">Vocabulary size / limited: </dt>
                                <dd className="inline">
                                    {run.vocabulary_size} / {run.vocabulary_limited ? "yes" : "no"}
                                </dd>
                            </div>
                            {run.limits &&
                                Object.entries(run.limits).map(([name, value]) => (
                                    <div key={name}>
                                        <dt className="inline opacity-70">{name.replace(/_/g, " ")}: </dt>
                                        <dd className="inline">{value}</dd>
                                    </div>
                                ))}
                        </dl>
                    </details>
                    <section aria-label="Response cluster items" className="space-y-3">
                        <div className="flex gap-2 items-center flex-wrap">
                            <h4 className="font-semibold text-sm">Selected findings</h4>
                            <button
                                className="btn btn-ghost btn-xs"
                                disabled={items.isFetching}
                                onClick={() => {
                                    void items.refetch();
                                }}
                            >
                                Refresh cluster items
                            </button>
                        </div>
                        <p className="text-xs opacity-70">
                            Stable finding UUID order, up to 50 items per page. Distance is cosine distance in [0, 2],
                            not a vulnerability score.
                        </p>
                        {items.isLoading && <p role="status">Loading cluster items…</p>}
                        <ActionError error={items.error} action="Could not read cluster items" />
                        {invalidMembership && (
                            <p role="alert" className="text-error">
                                An item refers to a group absent from this run. Refresh the selected run and items
                                before using this result.
                            </p>
                        )}
                        {items.isSuccess && !items.data.length && (
                            <p className="text-sm">No cluster items on this page.</p>
                        )}
                        {!invalidMembership && (
                            <ul className="space-y-3">
                                {items.data?.map((item) => (
                                    <li
                                        key={item.finding_id}
                                        className="border border-base-300 rounded-box p-3 text-sm space-y-2 min-w-0"
                                    >
                                        <div className="flex gap-2 flex-wrap">
                                            <strong>{item.state}</strong>
                                            <Link
                                                className="link link-primary break-all"
                                                to={`/findings/${encodeURIComponent(item.finding_id)}`}
                                                state={{
                                                    from: `/campaigns/${encodeURIComponent(campaignId)}?response_cluster=${encodeURIComponent(id)}`,
                                                }}
                                            >
                                                Finding {item.finding_id}
                                            </Link>
                                        </div>
                                        {item.cluster_id !== undefined && <p>Group: {item.cluster_id}</p>}
                                        {item.distance !== undefined && (
                                            <p>Cosine distance: {item.distance.toPrecision(6)}</p>
                                        )}
                                        {item.reason_code && (
                                            <p className="break-all">
                                                Reason: <code>{item.reason_code}</code>
                                            </p>
                                        )}
                                        {item.reason_code === "MINIMIZED_RESPONSE_UNAVAILABLE" && (
                                            <p className="text-warning">
                                                Excluded because the artifact was changed during minimization; no
                                                original or reduced response was used for grouping.
                                            </p>
                                        )}
                                        <dl className="text-xs space-y-1">
                                            {item.artifact_id && (
                                                <div className="break-all">
                                                    <dt className="inline opacity-70">Artifact: </dt>
                                                    <dd className="inline font-mono">{item.artifact_id}</dd>
                                                </div>
                                            )}
                                            {item.artifact_sha256 && (
                                                <div className="break-all">
                                                    <dt className="inline opacity-70">Artifact SHA-256: </dt>
                                                    <dd className="inline font-mono">{item.artifact_sha256}</dd>
                                                </div>
                                            )}
                                            {item.source !== undefined && (
                                                <div>
                                                    <dt className="inline opacity-70">Source: </dt>
                                                    <dd className="inline break-all">{item.source}</dd>
                                                </div>
                                            )}
                                            {item.exchange_index !== undefined && (
                                                <div>
                                                    <dt className="inline opacity-70">Exchange index: </dt>
                                                    <dd className="inline">{item.exchange_index}</dd>
                                                </div>
                                            )}
                                            {item.captured_bytes !== undefined && (
                                                <div>
                                                    <dt className="inline opacity-70">Captured bytes: </dt>
                                                    <dd className="inline">{item.captured_bytes}</dd>
                                                </div>
                                            )}
                                        </dl>
                                    </li>
                                ))}
                            </ul>
                        )}
                        <Pagination
                            offset={offset}
                            limit={50}
                            hasMore={
                                !items.error &&
                                !invalidMembership &&
                                (items.data?.length ?? 0) === 50 &&
                                offset + 50 < 200
                            }
                            onPageChange={setOffset}
                        />
                    </section>
                </>
            )}
        </section>
    );
}
