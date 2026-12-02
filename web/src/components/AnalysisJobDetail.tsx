import { useEffect, useRef, useState } from "react";
import { Link } from "react-router-dom";
import {
    useAnalysisJob,
    useAnalysisJobItems,
    useAnalysisJobSubmission,
    useCancelAnalysisJob,
    useRefreshAnalysisResults,
} from "@/hooks/analysisJobs";
import { useCommandNavigation } from "@/hooks/useCommandNavigation";
import { analysisJobLabels, isActiveAnalysisJob, type AnalysisJob } from "@/types/analysisJobs";
import { ActionError } from "./ActionError";
import { Pagination } from "./Pagination";
import { formatDateTime } from "./TimeAgo";
import { WorkProgress } from "./WorkProgress";

const outcomeText = {
    queued: "Waiting for the server worker.",
    running: "The server is processing this job.",
    completed: "Completed: all items succeeded or were deliberately skipped.",
    partial: "Partial: some items succeeded and others failed or were interrupted.",
    failed: "Failed: errors occurred without a successful item.",
    cancelled: "Cancelled by request. Inspect individual item outcomes below.",
    interrupted: "Interrupted. The server will not automatically repeat this job after restart.",
};

// Retrying is a new job; successes and the parent's immutable history remain intact.
function RetryJob({
    job,
    blocked,
    onCreated,
}: {
    job: AnalysisJob;
    blocked: boolean;
    onCreated: (id: string) => void;
}) {
    const retry = useAnalysisJobSubmission(job.campaign_id, job.job_id);
    const captureNavigation = useCommandNavigation();
    const [approved, setApproved] = useState(false);
    const { attempt } = retry;
    const pending = attempt?.phase === "sending";
    const unknown = attempt?.phase === "unknown";
    const accepted = attempt?.phase === "accepted" ? attempt.jobId : undefined;
    const open = (id: string) => {
        retry.acknowledge(id);
        onCreated(id);
    };
    async function submit() {
        if (accepted) {
            open(accepted);
            return;
        }
        const canOpen = captureNavigation();
        try {
            const id = await retry.submit(undefined);
            if (id && canOpen()) open(id);
        } catch {
            /* An uncertain submission keeps its identity. */
        }
    }
    return (
        <details className="border border-base-300 rounded-box p-3 space-y-3">
            <summary className="cursor-pointer text-sm font-semibold">Retry unsuccessful items</summary>
            <p className="text-sm">
                Creates a new job for failed, cancelled and interrupted items only. The parent and its successes remain
                unchanged. An unknown outcome may mean the local model already processed the call; retrying can repeat
                local model work.
            </p>
            <label className="flex gap-2 items-start text-sm">
                <input
                    type="checkbox"
                    className="checkbox checkbox-sm"
                    checked={approved || !!attempt}
                    disabled={!!attempt}
                    onChange={(event) => setApproved(event.target.checked)}
                />
                I authorize repeated local model calls, including items with unknown outcomes.
            </label>
            <ActionError error={retry.error} action="Could not obtain a retry job receipt" />
            {unknown && (
                <p role="status" className="text-sm text-warning">
                    Check saved jobs before proceeding. Retry the same request to recover its receipt using the same
                    Idempotency-Key.
                </p>
            )}
            <button
                type="button"
                className="btn btn-sm btn-accent"
                disabled={pending || (!attempt && (!approved || blocked))}
                onClick={() => {
                    void submit();
                }}
            >
                {pending
                    ? "Submitting…"
                    : accepted
                      ? "Open accepted job"
                      : unknown
                        ? "Retry same retry request"
                        : "Create retry job"}
            </button>
            {blocked && !attempt && (
                <p className="text-xs opacity-70">
                    Refresh saved jobs and wait for the active job to finish before creating another.
                </p>
            )}
        </details>
    );
}

export function AnalysisJobDetail({
    id,
    campaignId,
    blocked,
    onSelect,
}: {
    id: string;
    campaignId: string;
    blocked: boolean;
    onSelect: (id: string) => void;
}) {
    const detail = useAnalysisJob(id);
    const job = detail.data?.campaign_id === campaignId ? detail.data : undefined;
    const active = !!job && isActiveAnalysisJob(job);
    const [offset, setOffset] = useState(0);
    const items = useAnalysisJobItems(job ? id : "", offset, active);
    const cancel = useCancelAnalysisJob();
    const refreshResults = useRefreshAnalysisResults();
    const lastTerminal = useRef("");
    // A terminal receipt refreshes affected read models once, including the last item page.
    useEffect(() => {
        if (job && !isActiveAnalysisJob(job) && lastTerminal.current !== `${job.job_id}:${job.updated_at}`) {
            lastTerminal.current = `${job.job_id}:${job.updated_at}`;
            refreshResults(job);
        }
    }, [job, refreshResults]);
    if (detail.isLoading) return <p role="status">Loading saved job…</p>;
    return (
        <section aria-label="Selected analysis job" className="space-y-4 min-w-0">
            <ActionError error={detail.error} action="Could not read job; automatic updates paused" />
            {detail.data && !job && (
                <p role="alert" className="text-error">
                    This job belongs to a different campaign. Select a job from this campaign's saved history.
                </p>
            )}
            <button
                className="btn btn-ghost btn-sm"
                disabled={detail.isFetching}
                onClick={() => {
                    void detail.refetch();
                }}
            >
                Refresh selected job
            </button>
            {job && (
                <>
                    <div className="flex gap-2 items-center flex-wrap">
                        <h3 className="font-semibold">{analysisJobLabels[job.status]}</h3>
                        <code className="text-xs break-all">{job.job_id}</code>
                    </div>
                    <p role="status" className="text-sm">
                        {outcomeText[job.status]}
                    </p>
                    {job.cancel_requested && active && (
                        <p role="status" className="text-warning text-sm">
                            Stop requested. An in-flight model call may still be running; the job is not terminal yet.
                        </p>
                    )}
                    {job.error_code && (
                        <p className="text-warning text-sm">
                            Job error: <code>{job.error_code}</code>
                        </p>
                    )}
                    <WorkProgress
                        label={
                            detail.error
                                ? "Saved analysis state"
                                : job.cancel_requested && active
                                  ? "Stopping analysis"
                                  : analysisJobLabels[job.status]
                        }
                        phase={
                            detail.error
                                ? "unknown"
                                : job.status === "queued"
                                  ? "queued"
                                  : job.status === "running"
                                    ? "active"
                                    : job.status === "completed"
                                      ? "finished"
                                      : "error"
                        }
                        since={job.created_at}
                        until={job.finished_at}
                        asOf={detail.error || (!active && !job.finished_at) ? job.updated_at : undefined}
                        timingLabel="Since queued"
                        completed={job.succeeded + job.failed + job.skipped + job.cancelled + job.interrupted}
                        total={
                            job.queued +
                                job.running +
                                job.succeeded +
                                job.failed +
                                job.skipped +
                                job.cancelled +
                                job.interrupted ===
                            job.total
                                ? job.total
                                : undefined
                        }
                    />
                    <dl className="grid grid-cols-2 sm:grid-cols-4 gap-3 text-sm">
                        {(
                            [
                                "total",
                                "queued",
                                "running",
                                "succeeded",
                                "failed",
                                "skipped",
                                "cancelled",
                                "interrupted",
                            ] as const
                        ).map((counter) => (
                            <div key={counter}>
                                <dt className="capitalize opacity-70">{counter}</dt>
                                <dd className="font-semibold" data-testid={`job-count-${counter}`}>
                                    {job[counter]}
                                </dd>
                            </div>
                        ))}
                    </dl>
                    <dl className="text-xs space-y-1 break-words">
                        <div>
                            <dt className="inline opacity-70">Requested model: </dt>
                            <dd className="inline">{job.model_requested || "Not recorded"}</dd>
                        </div>
                        <div>
                            <dt className="inline opacity-70">Mode: </dt>
                            <dd className="inline">{job.mode}</dd>
                        </div>
                        <div>
                            <dt className="inline opacity-70">Created: </dt>
                            <dd className="inline">{formatDateTime(job.created_at)}</dd>
                        </div>
                        <div>
                            <dt className="inline opacity-70">Updated: </dt>
                            <dd className="inline">{formatDateTime(job.updated_at)}</dd>
                        </div>
                        <div>
                            <dt className="inline opacity-70">Deadline: </dt>
                            <dd className="inline">{formatDateTime(job.deadline_at)}</dd>
                        </div>
                        {job.finished_at && (
                            <div>
                                <dt className="inline opacity-70">Finished: </dt>
                                <dd className="inline">{formatDateTime(job.finished_at)}</dd>
                            </div>
                        )}
                        {job.retry_of && (
                            <div>
                                <dt className="inline opacity-70">Retry of: </dt>
                                <dd className="inline">
                                    <Link
                                        className="link break-all"
                                        to={`?analysis_job=${encodeURIComponent(job.retry_of)}#analysis-jobs`}
                                    >
                                        {job.retry_of}
                                    </Link>
                                </dd>
                            </div>
                        )}
                    </dl>
                    {active && (
                        <button
                            className="btn btn-outline btn-warning btn-sm"
                            disabled={cancel.isPending || job.cancel_requested}
                            onClick={() => cancel.mutate(job.job_id)}
                        >
                            {job.cancel_requested
                                ? "Stop requested"
                                : cancel.isPending
                                  ? "Requesting stop…"
                                  : "Stop analysis job"}
                        </button>
                    )}
                    <ActionError error={cancel.error} action="Could not request stop" />
                    {!active && job.failed + job.cancelled + job.interrupted > 0 && (
                        <RetryJob key={id} job={job} blocked={blocked || !!detail.error} onCreated={onSelect} />
                    )}
                    <section aria-label="Analysis job items" className="space-y-3">
                        <div className="flex gap-2 items-center flex-wrap">
                            <h4 className="font-semibold text-sm">Items</h4>
                            <button
                                className="btn btn-ghost btn-xs"
                                disabled={items.isFetching}
                                onClick={() => {
                                    void items.refetch();
                                }}
                            >
                                Refresh items
                            </button>
                        </div>
                        {items.isLoading && <p role="status">Loading job items…</p>}
                        <ActionError error={items.error} action="Could not read items; automatic item updates paused" />
                        {items.isSuccess && !items.data.length && <p className="text-sm">No items on this page.</p>}
                        <ol className="space-y-2">
                            {items.data?.map((item) => (
                                <li
                                    key={item.ordinal}
                                    className="border border-base-300 rounded-box p-3 space-y-2 text-sm min-w-0"
                                >
                                    <div className="flex gap-2 flex-wrap">
                                        <span>#{item.ordinal}</span>
                                        <strong>{item.status}</strong>
                                        <Link
                                            className="link link-primary break-all"
                                            to={`/findings/${encodeURIComponent(item.finding_id)}`}
                                        >
                                            Finding {item.finding_id}
                                        </Link>
                                    </div>
                                    {item.analysis_id && (
                                        <Link
                                            className="link link-primary break-all block"
                                            to={`/findings/${encodeURIComponent(item.finding_id)}?analysis_id=${encodeURIComponent(item.analysis_id)}`}
                                        >
                                            Analysis {item.analysis_id}
                                        </Link>
                                    )}
                                    {item.error_code && (
                                        <p className="text-warning break-all">
                                            Item error: <code>{item.error_code}</code>
                                        </p>
                                    )}
                                    {item.outcome_unknown && (
                                        <p className="text-warning">
                                            Unknown outcome: the provider call may already have run. This is not a
                                            successful result. Repeating it may incur another charge.
                                        </p>
                                    )}
                                    <p className="text-xs opacity-70">Updated: {formatDateTime(item.updated_at)}</p>
                                </li>
                            ))}
                        </ol>
                        <Pagination
                            offset={offset}
                            limit={50}
                            hasMore={!items.error && (items.data?.length ?? 0) === 50}
                            onPageChange={setOffset}
                        />
                    </section>
                </>
            )}
        </section>
    );
}
