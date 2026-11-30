import { useRef, useState, useEffect, useLayoutEffect } from "react";
import { Link, useSearchParams } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { getCrawl, stopCrawl } from "@/api/crawl";
import { assertCurrentAPIAccess, getAPIAccessRevision, useAPIAccessRevision } from "@/api/access";
import { crawlActive, type CrawlConfig } from "@/types/crawl";
import { CrawlForm } from "@/components/CrawlForm";
import { ActionError } from "@/components/ActionError";
import { CrawlCreationStatus } from "@/components/CrawlCreationStatus";
import { useResourceCreation } from "@/hooks/resourceCreation";
import { WorkProgress } from "@/components/WorkProgress";
import { trafficActivityKey, useTrafficActivity } from "@/hooks/trafficActivity";
import { TrafficNextSteps } from "@/components/TrafficNextSteps";

export default function CrawlPage() {
    const [params, setParams] = useSearchParams();
    const id = params.get("id") ?? "";
    const accessRevision = useAPIAccessRevision();
    const qc = useQueryClient();
    const [lookup, setLookup] = useState(id);
    const creation = useResourceCreation("start_crawl");
    const [stoppingJobs, setStoppingJobs] = useState<ReadonlySet<string>>(() => new Set());
    const [error, setError] = useState<Error | null>(null);
    const [shown, setShown] = useState(50);
    const stopFlights = useRef(new Set<string>());
    const stopScope = `${accessRevision}:${id}`;
    const visibleStopScope = useRef(stopScope);
    const stopping = stoppingJobs.has(stopScope);
    const job = useQuery({
        queryKey: ["crawl", id],
        queryFn: ({ signal }) => getCrawl(id, signal),
        enabled: !!id,
        retry: false,
        refetchInterval: (query) => (crawlActive(query.state.data?.status) ? 1500 : false),
    });
    const activity = useTrafficActivity();
    const saving =
        !activity.error &&
        activity.data?.some((item) => item.kind === "crawl" && item.id === id && item.phase === "saving");
    const active = crawlActive(job.data?.status) || saving;
    useEffect(() => {
        setShown(50);
        setLookup(id);
    }, [id]);
    useLayoutEffect(() => {
        visibleStopScope.current = stopScope;
        setError(null);
    }, [stopScope]);
    useEffect(() => {
        if (job.data) {
            void qc.invalidateQueries({ queryKey: ["recordings"] });
        }
    }, [job.data?.updated_at, qc]);
    // Creation owns the key and immutable request; job reads begin only after completion.
    const start = async (config: CrawlConfig) => {
        setError(null);
        try {
            const created = await creation.mutateAsync(config);
            setParams({ id: created.id });
            return true;
        } catch {
            return false;
        } finally {
            void qc.invalidateQueries({ queryKey: trafficActivityKey });
        }
    };
    const stop = async () => {
        if (getAPIAccessRevision() !== accessRevision || stopFlights.current.has(stopScope)) return;
        // A different job can be stopped while this acknowledgement is pending.
        stopFlights.current.add(stopScope);
        setStoppingJobs(new Set(stopFlights.current));
        setError(null);
        try {
            await stopCrawl(id);
            // A stop acknowledgement can predate the latest observed job state.
            assertCurrentAPIAccess(accessRevision);
            void qc.invalidateQueries({ queryKey: ["crawl", id], exact: true });
        } catch (cause) {
            if (visibleStopScope.current === stopScope && getAPIAccessRevision() === accessRevision) {
                setError(cause instanceof Error ? cause : new Error("Could not stop crawl."));
            }
        } finally {
            stopFlights.current.delete(stopScope);
            setStoppingJobs(new Set(stopFlights.current));
            void qc.invalidateQueries({ queryKey: trafficActivityKey });
        }
    };
    return (
        <div className="min-w-0 w-full max-w-5xl space-y-6">
            <header className="ff-page-header">
                <div className="min-w-0">
                    <p className="ff-page-eyebrow">01 / INPUT · DISCOVERY</p>
                    <h1 className="text-2xl font-bold">Crawling</h1>
                    <p className="ff-page-intro">
                        Automatically collect HTTP requests within the specified site scope. Choose a crawl method and
                        limits.
                    </p>
                </div>
                <Link className="btn btn-outline btn-sm" to="/recordings">
                    View recordings
                </Link>
            </header>
            <ActionError error={error} action="Crawl action failed" />
            {id && (
                <section
                    aria-label="Crawl job"
                    className={`ff-process-card rounded-box border border-base-300 p-4 space-y-3 min-w-0${active && !job.error ? " is-working" : ""}`}
                >
                    <div className="flex items-start justify-between gap-3 flex-wrap">
                        <div className="min-w-0">
                            <h2 className="font-semibold">Crawl job</h2>
                            {job.data && <p className="text-sm break-words">{job.data.target_url}</p>}
                        </div>
                        {crawlActive(job.data?.status) && (
                            <button
                                className="btn btn-error btn-sm"
                                disabled={stopping || job.data?.status === "STOPPING"}
                                onClick={() => {
                                    void stop();
                                }}
                            >
                                {stopping || job.data?.status === "STOPPING" ? "Stopping crawl…" : "Stop crawl"}
                            </button>
                        )}
                    </div>
                    {job.isLoading && <p role="status">Loading crawl status…</p>}
                    <ActionError error={job.error} action="Could not load crawl status" />
                    {job.data && (
                        <>
                            <WorkProgress
                                observe={false}
                                label={
                                    job.error
                                        ? "Crawl state could not be refreshed"
                                        : saving
                                          ? "Saving crawl results"
                                          : job.data.status === "QUEUED"
                                            ? "Starting crawler"
                                            : job.data.status === "RUNNING"
                                              ? "Collecting traffic"
                                              : job.data.status === "STOPPING"
                                                ? "Stopping collection"
                                                : job.data.status === "FAILED"
                                                  ? "Crawl failed"
                                                  : job.data.status === "STOPPED"
                                                    ? "Crawl stopped"
                                                    : "Crawl complete"
                                }
                                phase={
                                    job.error
                                        ? "unknown"
                                        : saving || job.data.status === "QUEUED"
                                          ? "transition"
                                          : active
                                            ? "active"
                                            : job.data.status === "FAILED"
                                              ? "error"
                                              : "finished"
                                }
                                since={job.data.created_at}
                                until={job.data.completed_at}
                                asOf={
                                    job.error || (!active && !job.data.completed_at) ? job.data.updated_at : undefined
                                }
                                timingLabel="Since queued"
                                updatedAt={job.data.updated_at}
                            />
                            <dl className="ff-process-metrics">
                                <div>
                                    <dt>Pages visited</dt>
                                    <dd>{job.data.stats.visited.toLocaleString()}</dd>
                                </div>
                                <div>
                                    <dt>Recordings saved</dt>
                                    <dd>{job.data.stats.recorded.toLocaleString()}</dd>
                                </div>
                            </dl>
                            {job.data.partial && (
                                <p role="status" className="text-warning">
                                    Partial results: a limit, cancellation or error interrupted discovery.
                                </p>
                            )}
                            <details className="ff-finding-details text-sm">
                                <summary>Crawl details</summary>
                                <div className="space-y-2 pb-2">
                                    <p>
                                        Status: <strong>{job.data.status}</strong> · {job.data.mode}
                                    </p>
                                    <p className="text-xs font-mono break-all">{id}</p>
                                    <dl className="flex flex-wrap gap-4">
                                        {(["discovered", "requests", "skipped", "errors"] as const).map((label) => (
                                            <div key={label}>
                                                <dt className="capitalize opacity-70">{label}</dt>
                                                <dd>{job.data!.stats[label]}</dd>
                                            </div>
                                        ))}
                                    </dl>
                                    <p className="text-xs opacity-70">
                                        Requests include robots, login, redirects and browser traffic. Recorded counts
                                        describe captured results, not complete website coverage.
                                    </p>
                                    {job.data.messages?.length ? (
                                        <ul className="list-disc pl-5 text-xs space-y-1">
                                            {job.data.messages.map((message, index) => (
                                                <li key={index} className="break-words">
                                                    {message}
                                                </li>
                                            ))}
                                        </ul>
                                    ) : null}
                                </div>
                            </details>
                            <h3 className="font-semibold text-sm">
                                Result recordings ({job.data.recording_ids?.length ?? 0})
                            </h3>
                            <ul
                                aria-label="Crawl recordings"
                                className="text-xs font-mono max-h-64 overflow-auto space-y-2"
                            >
                                {job.data.recording_ids?.slice(0, shown).map((recording) => (
                                    <li key={recording}>
                                        <Link className="link link-primary break-all" to={`/recordings/${recording}`}>
                                            {recording}
                                        </Link>
                                    </li>
                                ))}
                            </ul>
                            {(job.data.recording_ids?.length ?? 0) > shown && (
                                <button className="btn btn-sm" onClick={() => setShown((value) => value + 50)}>
                                    Show more result recordings
                                </button>
                            )}
                        </>
                    )}
                    <button
                        className="btn btn-ghost btn-sm"
                        disabled={job.isFetching}
                        onClick={() => {
                            void job.refetch();
                        }}
                    >
                        Refresh crawl status
                    </button>
                </section>
            )}
            <section aria-label="New crawl" className="ff-flat-form space-y-4">
                <h2 className="font-semibold text-lg">New crawl</h2>
                <CrawlCreationStatus
                    attempt={creation.attempt}
                    isPending={creation.isPending}
                    hasDraft={creation.hasDraft}
                    error={creation.error}
                    crawlId={creation.data?.id}
                    onRetry={() => {
                        void creation
                            .retry()
                            .then((created) => setParams({ id: created.id }))
                            .catch(() => {});
                    }}
                    onNewAttempt={creation.newAttempt}
                    onPause={creation.pause}
                />
                <CrawlForm
                    pending={creation.isPending}
                    locked={!!creation.attempt || crawlActive(job.data?.status)}
                    completedId={creation.data?.id}
                    onStart={start}
                />
            </section>
            <TrafficNextSteps />
            <details aria-label="Open saved crawl" className="ff-saved-crawl">
                <summary className="cursor-pointer text-sm font-semibold">Open a saved crawl</summary>
                <div className="ff-lookup-panel mt-3">
                    <div>
                        <h2 className="font-semibold text-sm">Resume a saved crawl</h2>
                        <p className="text-xs opacity-70 mt-1">
                            Open a job by its ID to view its status and captured recordings.
                        </p>
                    </div>
                    <form
                        className="flex items-end gap-2 flex-wrap"
                        onSubmit={(event) => {
                            event.preventDefault();
                            setError(null);
                            setParams({ id: lookup.trim() });
                        }}
                    >
                        <label className="text-sm min-w-0">
                            Open existing job ID
                            <input
                                aria-label="Open crawl job ID"
                                className="input input-sm w-full"
                                required
                                pattern="[0-9a-fA-F-]{36}"
                                value={lookup}
                                onChange={(event) => setLookup(event.target.value)}
                            />
                        </label>
                        <button className="btn btn-sm" type="submit">
                            Open job
                        </button>
                    </form>
                </div>
            </details>
        </div>
    );
}
