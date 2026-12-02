import { useState } from "react";
import { useSearchParams } from "react-router-dom";
import { useAnalysisJobs } from "@/hooks/analysisJobs";
import { analysisJobLabels, isActiveAnalysisJob } from "@/types/analysisJobs";
import { AnalysisJobCreate } from "./AnalysisJobCreate";
import { AnalysisJobDetail } from "./AnalysisJobDetail";
import { ActionError } from "./ActionError";
import { Pagination } from "./Pagination";
import { formatDateTime } from "./TimeAgo";

// Navigation restores saved server receipts through GETs, never by resubmitting a batch.
export function CampaignAnalysisJobs({ campaignId }: { campaignId: string }) {
    const [params, setParams] = useSearchParams();
    const [offset, setOffset] = useState(0);
    const [createOpen, setCreateOpen] = useState(false);
    const latest = useAnalysisJobs(campaignId, 0);
    const history = useAnalysisJobs(campaignId, offset);
    const selected = params.get("analysis_job") || latest.data?.[0]?.job_id || "";
    const active = latest.data?.find(isActiveAnalysisJob);
    const blocked = !latest.isSuccess || latest.isFetching || !!latest.error || !!active;
    function select(id: string) {
        const next = new URLSearchParams(params);
        next.set("analysis_job", id);
        setParams(next, { preventScrollReset: true });
    }
    function created(id: string) {
        select(id);
        setCreateOpen(false);
        setOffset(0);
    }
    return (
        <section id="analysis-jobs" aria-label="Batch analysis jobs" className="card bg-base-200 min-w-0">
            <div className="card-body p-4 space-y-4 min-w-0">
                <div className="flex items-center gap-2 justify-between flex-wrap">
                    <h2 className="font-semibold">Batch analysis jobs</h2>
                    <div className="flex gap-2 flex-wrap">
                        <button
                            className="btn btn-sm"
                            disabled={latest.isFetching || history.isFetching}
                            onClick={() => {
                                void latest.refetch();
                                if (offset) void history.refetch();
                            }}
                        >
                            Refresh saved jobs
                        </button>
                        <button
                            className="btn btn-accent btn-sm"
                            aria-expanded={createOpen}
                            onClick={() => setCreateOpen(true)}
                        >
                            Batch LLM analyze
                        </button>
                    </div>
                </div>
                <p className="text-sm opacity-70">
                    Status and counts come from saved jobs. Reloading or leaving this page does not start, retry or
                    cancel model calls. Formal findings and human review labels remain independent of advisory model
                    results.
                </p>
                {active && (
                    <p className="text-sm">
                        A job is active.{" "}
                        <button className="link" onClick={() => select(active.job_id)}>
                            View active job
                        </button>
                    </p>
                )}
                {createOpen && <AnalysisJobCreate campaignId={campaignId} blocked={blocked} onCreated={created} />}
                <section aria-label="Saved analysis jobs" className="space-y-3">
                    <h3 className="font-semibold text-sm">Saved jobs</h3>
                    {history.isLoading && <p role="status">Loading saved jobs…</p>}
                    <ActionError
                        error={latest.error || history.error}
                        action="Could not read saved jobs; automatic history updates paused"
                    />
                    {history.isSuccess && !history.data.length && (
                        <p className="text-sm">No saved jobs on this page.</p>
                    )}
                    <ul className="space-y-2">
                        {history.data?.map((job) => (
                            <li key={job.job_id}>
                                <button
                                    type="button"
                                    aria-pressed={selected === job.job_id}
                                    className={`w-full text-left border rounded-box p-2 space-y-1 ${selected === job.job_id ? "border-primary" : "border-base-300"}`}
                                    onClick={() => select(job.job_id)}
                                >
                                    <span className="block font-semibold text-sm">
                                        {analysisJobLabels[job.status]} · {formatDateTime(job.created_at)}
                                        {job.cancel_requested && isActiveAnalysisJob(job) ? " · Stop requested" : ""}
                                    </span>
                                    <code className="block text-xs break-all">{job.job_id}</code>
                                    <span className="block text-xs">
                                        {job.total} items · {job.succeeded} succeeded · {job.failed} failed
                                        {job.retry_of ? " · Retry job" : ""}
                                    </span>
                                </button>
                            </li>
                        ))}
                    </ul>
                    <Pagination
                        offset={offset}
                        limit={20}
                        hasMore={!history.error && (history.data?.length ?? 0) === 20}
                        onPageChange={setOffset}
                    />
                </section>
                {selected && (
                    <AnalysisJobDetail
                        key={selected}
                        id={selected}
                        campaignId={campaignId}
                        blocked={blocked}
                        onSelect={created}
                    />
                )}
            </div>
        </section>
    );
}
