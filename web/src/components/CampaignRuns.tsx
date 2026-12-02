import { useState } from "react";
import { useSearchParams } from "react-router-dom";
import { CAMPAIGN_RUN_PAGE_SIZE, MAX_CAMPAIGN_RUN_OFFSET } from "@/api/campaignRuns";
import { useCampaignRun, useCampaignRuns } from "@/hooks/campaignRuns";
import type { CampaignStatus } from "@/types/api";
import { CampaignStatusBadge } from "./StatusBadge";
import { ActionError } from "./ActionError";
import { Pagination } from "./Pagination";
import { formatDateTime } from "./TimeAgo";
import { runCompletionLabel } from "@/utils/runCompletion";
import { CampaignRunInputs, RunInputAvailability } from "./CampaignRunInputs";

// History selects immutable run identities; navigation never starts a campaign.
export function CampaignRuns({
    campaignId,
    status,
    activeRunId,
}: {
    campaignId: string;
    status: CampaignStatus;
    activeRunId?: string;
}) {
    const [offset, setOffset] = useState(0);
    const [params, setParams] = useSearchParams();
    const history = useCampaignRuns(campaignId, offset, status);
    const selected = params.get("campaign_run") || history.data?.[0]?.id || "";
    const detail = useCampaignRun(campaignId, selected);
    const run = detail.data;
    const select = (id: string) => {
        const next = new URLSearchParams(params);
        next.set("campaign_run", id);
        setParams(next, { preventScrollReset: true });
    };

    return (
        <section aria-label="Campaign run history" className="space-y-4 min-w-0">
            <div className="flex items-center justify-between flex-wrap gap-2">
                <h2 className="font-semibold">Main campaign runs</h2>
                <button
                    type="button"
                    className="btn btn-sm"
                    disabled={history.isFetching || detail.isFetching}
                    onClick={() => {
                        void history.refetch({ cancelRefetch: false });
                        if (selected) void detail.refetch({ cancelRefetch: false });
                    }}
                >
                    Refresh run history
                </button>
            </div>
            <p className="text-sm opacity-70">
                Each start creates a separate main run. These counters exclude manual reproduction attempts, whose
                measurements appear on the finding. Observed findings include findings seen in earlier runs; an
                observation is not a new triage confirmation. Historical configuration is private.
            </p>
            {history.isLoading && <p role="status">Loading campaign runs…</p>}
            <ActionError
                error={history.error}
                action="Could not refresh run history; showing the last available page"
            />
            {history.isSuccess && !history.data.length && <p className="text-sm">No campaign runs on this page.</p>}
            <ul className="space-y-2">
                {history.data?.map((row) => (
                    <li key={row.id}>
                        <button
                            type="button"
                            aria-pressed={selected === row.id}
                            aria-label={`View run ${row.id}`}
                            className={`w-full text-left rounded-box border p-3 space-y-2 ${selected === row.id ? "border-primary" : "border-base-300"}`}
                            onClick={() => select(row.id)}
                        >
                            <span className="flex items-center gap-2 flex-wrap">
                                <CampaignStatusBadge status={row.status} />
                                <span className="text-sm">{formatDateTime(row.created_at)}</span>
                                {row.id === activeRunId && (
                                    <span className="badge badge-outline badge-sm">Latest main run</span>
                                )}
                            </span>
                            <span className="block font-mono text-xs break-all">{row.id}</span>
                            <span className="block text-sm">
                                {row.tests_done} tests · {row.findings_total} new findings · {row.observed_findings}{" "}
                                unique findings observed
                            </span>
                            <RunInputAvailability run={row} />
                        </button>
                    </li>
                ))}
            </ul>
            <Pagination
                offset={offset}
                limit={CAMPAIGN_RUN_PAGE_SIZE}
                hasMore={
                    !history.error &&
                    history.data?.length === CAMPAIGN_RUN_PAGE_SIZE &&
                    offset + CAMPAIGN_RUN_PAGE_SIZE <= MAX_CAMPAIGN_RUN_OFFSET
                }
                onPageChange={setOffset}
            />

            {/* Details use the exact selected receipt and retain errors without falling back. */}
            {selected && (
                <section
                    aria-label="Selected campaign run"
                    className="border border-base-300 rounded-box p-4 space-y-3 min-w-0"
                >
                    <h3 className="font-semibold">Selected run</h3>
                    {detail.isLoading && <p role="status">Loading selected run…</p>}
                    <ActionError error={detail.error} action="Could not read selected run" />
                    {run && (
                        <>
                            <p className="font-mono text-xs break-all">{run.id}</p>
                            <CampaignStatusBadge status={run.status} />
                            <dl className="grid grid-cols-1 sm:grid-cols-2 gap-3 text-sm">
                                <div>
                                    <dt className="opacity-60">Created</dt>
                                    <dd>{formatDateTime(run.created_at)}</dd>
                                </div>
                                <div>
                                    <dt className="opacity-60">Started</dt>
                                    <dd>{run.started_at ? formatDateTime(run.started_at) : "Not started"}</dd>
                                </div>
                                <div>
                                    <dt className="opacity-60">Finished</dt>
                                    <dd>{run.finished_at ? formatDateTime(run.finished_at) : "Not finished"}</dd>
                                </div>
                                <div>
                                    <dt className="opacity-60">Seed</dt>
                                    <dd className="font-mono break-all">{run.seed}</dd>
                                </div>
                                {run.source_run_id && (
                                    <div>
                                        <dt className="opacity-60">Repeated from</dt>
                                        <dd>
                                            <button
                                                type="button"
                                                className="link font-mono text-xs break-all"
                                                onClick={() => select(run.source_run_id!)}
                                            >
                                                {run.source_run_id}
                                            </button>
                                        </dd>
                                    </div>
                                )}
                                <div>
                                    <dt className="opacity-60">Tests completed</dt>
                                    <dd>{run.tests_done}</dd>
                                </div>
                                <div>
                                    <dt className="opacity-60">New findings</dt>
                                    <dd>{run.findings_total}</dd>
                                </div>
                                <div>
                                    <dt className="opacity-60">Unique findings observed</dt>
                                    <dd>{run.observed_findings}</dd>
                                </div>
                                <div>
                                    <dt className="opacity-60">Configuration format version</dt>
                                    <dd>{run.config_version}</dd>
                                </div>
                                {/* Missing historical build metadata remains explicitly unknown. */}
                                <div className="sm:col-span-2">
                                    <dt className="opacity-60">Run build</dt>
                                    <dd className="font-mono text-xs break-all">
                                        {run.build
                                            ? `${run.build.release} · ${run.build.go_version} · source ${run.build.source_sha256 || "unknown"}`
                                            : "Unknown (historical run)"}
                                    </dd>
                                </div>
                                <div>
                                    <dt className="opacity-60">Algorithm version</dt>
                                    <dd className="break-all">{run.algorithm_version}</dd>
                                </div>
                                <div>
                                    <dt className="opacity-60">Recording inputs</dt>
                                    <dd>{run.recording_ids?.length ?? "Not recorded"}</dd>
                                </div>
                                {run.completion_reason && (
                                    <div>
                                        <dt className="opacity-60">Completion reason</dt>
                                        <dd className="break-all">{runCompletionLabel(run.completion_reason)}</dd>
                                    </div>
                                )}
                                {run.corpus_sha256 && (
                                    <div className="sm:col-span-2">
                                        <dt className="opacity-60">Corpus fingerprint</dt>
                                        <dd className="font-mono text-xs break-all">{run.corpus_sha256}</dd>
                                    </div>
                                )}
                            </dl>
                            {run.execution.available ? (
                                <dl className="flex flex-wrap gap-5 text-sm">
                                    <div>
                                        <dt className="opacity-60">Requests sent</dt>
                                        <dd>{run.execution.requests_sent}</dd>
                                    </div>
                                    <div>
                                        <dt className="opacity-60">Request errors</dt>
                                        <dd>{run.execution.request_errors}</dd>
                                    </div>
                                </dl>
                            ) : (
                                <p className="text-sm opacity-70">
                                    Execution measurements are unavailable for this run.
                                </p>
                            )}
                            {/* Pin this identity before a repeat can prepend another run to history. */}
                            <CampaignRunInputs
                                key={`${campaignId}:${run.id}`}
                                run={run}
                                campaignStatus={status}
                                onAction={() => select(run.id)}
                            />
                        </>
                    )}
                </section>
            )}
        </section>
    );
}
