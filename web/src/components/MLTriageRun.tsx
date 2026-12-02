import { useState } from "react";
import { Link } from "react-router-dom";
import { useMLTriageItems, useMLTriageRun } from "@/hooks/mlTriage";
import { ActionError } from "./ActionError";
import { Pagination } from "./Pagination";
import { formatDateTime } from "./TimeAgo";

const score = (n?: number) =>
    n === undefined ? "Unavailable" : n.toLocaleString(undefined, { maximumSignificantDigits: 6 });
// Every selected finding is retained, including unscored rows and DBSCAN noise.
export function MLTriageRunDetails({ id, campaignId }: { id: string; campaignId: string }) {
    const query = useMLTriageRun(id),
        run = query.data?.campaign_id === campaignId ? query.data : undefined;
    const [offset, setOffset] = useState(0),
        items = useMLTriageItems(run ? id : "", offset);
    const inconsistent = items.data?.some(
        (item) => item.prediction && item.prediction.model_digest !== run?.model_digest,
    );
    return (
        <section aria-label="Selected ML triage run" className="space-y-4 min-w-0">
            {query.isLoading && <p role="status">Loading saved ML triage run…</p>}
            <ActionError error={query.error} action="Could not load ML triage run" />
            <button
                type="button"
                className="btn btn-ghost btn-sm"
                disabled={query.isFetching}
                onClick={() => {
                    void query.refetch();
                }}
            >
                Refresh selected ML triage run
            </button>
            {query.data && !run && (
                <p role="alert" className="text-error">
                    This ML triage run belongs to another campaign. Select a run from this campaign.
                </p>
            )}
            {run && (
                <>
                    <div className="flex items-center gap-2 flex-wrap">
                        <h3 className="font-semibold">Saved ML advice: {run.status}</h3>
                        <code className="text-xs break-all">{run.run_id}</code>
                    </div>
                    <p className="text-sm">
                        {run.selected} selected · {run.scored} with at least one score · {run.excluded} without scores.
                        Unscored findings were not deleted or hidden.
                    </p>
                    <p className="text-xs opacity-70">
                        Higher FP score means the classifier leans toward a human false-positive label. It is an
                        uncalibrated ML score, not a probability of vulnerability. Priority score is a learned relative
                        review order, not severity or exploitability.
                    </p>
                    <section
                        aria-label="ML triage clustering result"
                        className="border border-base-300 rounded-box p-3 text-sm space-y-2 min-w-0"
                    >
                        <h4 className="font-semibold">Embedding DBSCAN: {run.clustering_state}</h4>
                        {run.clustering_reason && (
                            <p className="break-all">
                                Reason: <code>{run.clustering_reason}</code>
                            </p>
                        )}
                        {run.clustering_state === "disabled" && <p>Clustering was not requested for this run.</p>}
                        {run.clustering_state === "unavailable" && (
                            <p>
                                Clustering was requested but unavailable. Existing classifier/ranker advice remains
                                separate.
                            </p>
                        )}
                        {run.clustering && (
                            <p>
                                {run.clustering.clusters} clusters · {run.clustering.noise} noise observations. Noise is
                                a DBSCAN assignment, not a vulnerability verdict.
                            </p>
                        )}
                        {run.cluster_config && (
                            <p className="text-xs">
                                Epsilon: {run.cluster_config.epsilon} · minimum samples:{" "}
                                {run.cluster_config.min_samples}
                            </p>
                        )}
                        {run.clustering_identity && (
                            <div className="text-xs space-y-1">
                                <p className="break-all">Pinned local model: {run.clustering_identity.model}</p>
                                <p className="font-mono break-all">
                                    Model digest: {run.clustering_identity.model_digest}
                                </p>
                                <p>Dimensions: {run.clustering_identity.dimension}</p>
                            </div>
                        )}
                        {run.clustering_input_sha256 && (
                            <p className="text-xs font-mono break-all">
                                Clustering input SHA-256: {run.clustering_input_sha256}
                            </p>
                        )}
                        {run.clustering_finding_ids && (
                            <details>
                                <summary className="cursor-pointer text-xs">
                                    Clustering input findings ({run.clustering_finding_ids.length})
                                </summary>
                                <p className="text-xs font-mono break-all">{run.clustering_finding_ids.join(", ")}</p>
                            </details>
                        )}
                    </section>
                    <details className="border border-base-300 rounded-box p-3 min-w-0">
                        <summary className="cursor-pointer font-semibold text-sm">
                            Run provenance and limitations
                        </summary>
                        <dl className="text-xs space-y-2 pt-3 break-all">
                            <div>
                                <dt>Saved</dt>
                                <dd>{formatDateTime(run.created_at)}</dd>
                            </div>
                            <div>
                                <dt>Model ID</dt>
                                <dd className="font-mono">{run.model_id}</dd>
                            </div>
                            <div>
                                <dt>Model digest</dt>
                                <dd className="font-mono">{run.model_digest}</dd>
                            </div>
                            <div>
                                <dt>Run input SHA-256</dt>
                                <dd className="font-mono">{run.input_sha256}</dd>
                            </div>
                        </dl>
                        <ul className="list-disc pl-5 text-xs space-y-1 mt-3">
                            {run.limitations.map((code, i) => (
                                <li key={i} className="break-all">
                                    {code}
                                </li>
                            ))}
                        </ul>
                    </details>
                    <section aria-label="ML triage finding advice" className="space-y-3 min-w-0">
                        <div className="flex items-center gap-2 flex-wrap">
                            <h4 className="font-semibold text-sm">All selected findings</h4>
                            <button
                                type="button"
                                className="btn btn-ghost btn-xs"
                                disabled={items.isFetching}
                                onClick={() => {
                                    void items.refetch();
                                }}
                            >
                                Refresh ML triage items
                            </button>
                        </div>
                        <p className="text-xs opacity-70">
                            Up to 50 items per page in the server's saved priority order, then finding ID. Training
                            snapshot members are in-sample; their scores do not demonstrate held-out quality.
                        </p>
                        {items.isLoading && <p role="status">Loading saved ML advice…</p>}
                        <ActionError error={items.error} action="Could not read ML triage items" />
                        {inconsistent && (
                            <p role="alert" className="text-error">
                                An item refers to a different model digest. Refresh the run and its items before using
                                these scores.
                            </p>
                        )}
                        {items.isSuccess && !items.data.length && (
                            <p role="status">No findings on this saved run page.</p>
                        )}
                        <ul className="space-y-3">
                            {items.data?.map((item) => (
                                <li
                                    key={item.finding_id}
                                    className="border border-base-300 rounded-box p-3 space-y-2 min-w-0 text-sm"
                                >
                                    <div className="flex gap-2 flex-wrap items-start">
                                        <Link
                                            className="link link-primary font-mono text-xs break-all"
                                            to={`/findings/${encodeURIComponent(item.finding_id)}`}
                                            state={{
                                                from: `/campaigns/${encodeURIComponent(campaignId)}?ml_triage_run=${encodeURIComponent(id)}`,
                                            }}
                                        >
                                            Finding {item.finding_id}
                                        </Link>
                                        <span>{item.state}</span>
                                    </div>
                                    <p>
                                        {item.training_member
                                            ? "In-sample — training snapshot member"
                                            : "Not a member of this model's training snapshot"}
                                    </p>
                                    {item.rank !== undefined && <p>Saved review rank: {item.rank}</p>}
                                    {item.reason_code && (
                                        <p className="break-all">
                                            Reason: <code>{item.reason_code}</code>
                                        </p>
                                    )}
                                    {!inconsistent && (
                                        <div className="grid sm:grid-cols-2 gap-3">
                                            <div>
                                                <p>Classifier: {item.prediction?.classifier.state ?? "Unavailable"}</p>
                                                <p>
                                                    Uncalibrated FP score:{" "}
                                                    {score(item.prediction?.classifier.false_positive_score)}
                                                </p>
                                                {item.prediction?.classifier.predicted_label && (
                                                    <p>
                                                        Predicted human label:{" "}
                                                        {item.prediction.classifier.predicted_label}
                                                    </p>
                                                )}
                                                {item.prediction?.classifier.reason_code && (
                                                    <p className="text-xs break-all">
                                                        {item.prediction.classifier.reason_code}
                                                    </p>
                                                )}
                                            </div>
                                            <div>
                                                <p>Ranker: {item.prediction?.ranker.state ?? "Unavailable"}</p>
                                                <p>
                                                    Relative priority score:{" "}
                                                    {score(item.prediction?.ranker.priority_score)}
                                                </p>
                                                {item.prediction?.ranker.reason_code && (
                                                    <p className="text-xs break-all">
                                                        {item.prediction.ranker.reason_code}
                                                    </p>
                                                )}
                                            </div>
                                        </div>
                                    )}
                                    <p>
                                        DBSCAN: {item.cluster_state}
                                        {item.cluster_state === "noise"
                                            ? " — noise (−1)"
                                            : item.cluster_id !== undefined
                                              ? ` — cluster ${item.cluster_id}`
                                              : ""}
                                        {item.cluster_core !== undefined
                                            ? ` · core: ${item.cluster_core ? "yes" : "no"}`
                                            : ""}
                                    </p>
                                    {item.cluster_reason && (
                                        <p className="text-xs break-all">Clustering reason: {item.cluster_reason}</p>
                                    )}
                                    {item.input_sha256 && (
                                        <details>
                                            <summary className="cursor-pointer text-xs">
                                                Finding input provenance
                                            </summary>
                                            <p className="font-mono text-xs break-all">
                                                Input SHA-256: {item.input_sha256}
                                            </p>
                                        </details>
                                    )}
                                </li>
                            ))}
                        </ul>
                        <Pagination
                            offset={offset}
                            limit={50}
                            hasMore={!items.error && (items.data?.length ?? 0) === 50 && offset + 50 < run.selected}
                            onPageChange={setOffset}
                        />
                    </section>
                </>
            )}
        </section>
    );
}
