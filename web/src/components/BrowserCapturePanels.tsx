import { useState, type ReactNode } from "react";
import { Link } from "react-router-dom";
import { BROWSER_CAPTURE_PAGE_SIZE, useBrowserCaptureRecordings } from "@/hooks/browserCapture";
import {
    browserCaptureActive,
    browserCaptureLabels,
    type BrowserCaptureConfig,
    type BrowserCaptureSession,
} from "@/types/browserCapture";
import { browserCaptureDraft, captureOrigin, captureReasonLabel } from "@/utils/browserCapture";
import { Pagination } from "./Pagination";
import { WorkProgress } from "./WorkProgress";
import { formatDateTime } from "./TimeAgo";

const detailCounters = {
    requests: "Requests",
    attempted: "Save attempts",
    failed: "Save failures",
    in_flight: "Saving now",
    truncated: "Truncated",
} as const;
export const settlementWarning = "Session save could not be confirmed";

export function RestoreBrowserStart({
    onSubmit,
}: {
    onSubmit: (draft: Omit<BrowserCaptureConfig, "id">) => Promise<unknown>;
}) {
    const [target, setTarget] = useState("");
    const [origins, setOrigins] = useState("");
    const [error, setError] = useState("");
    return (
        <details>
            <summary className="cursor-pointer py-2">Restore original start settings</summary>
            <form
                className="space-y-3"
                onSubmit={(event) => {
                    event.preventDefault();
                    setError("");
                    try {
                        const draft = browserCaptureDraft(target, origins);
                        void onSubmit(draft).catch(() => {});
                    } catch (error) {
                        setError(error instanceof Error ? error.message : "Review the original settings.");
                    }
                }}
            >
                <p>
                    Enter the original target and allowlist. This retry keeps the same session ID; the server rejects
                    settings that conflict with an existing session.
                </p>
                <label className="block">
                    Original target URL
                    <input
                        className="input input-bordered w-full mt-1"
                        aria-label="Original browser target URL"
                        type="url"
                        required
                        autoComplete="off"
                        value={target}
                        onChange={(event) => setTarget(event.target.value)}
                    />
                </label>
                <label className="block">
                    Original allowed origins
                    <textarea
                        className="textarea textarea-bordered w-full mt-1"
                        aria-label="Original browser allowed origins"
                        required
                        autoComplete="off"
                        value={origins}
                        onChange={(event) => setOrigins(event.target.value)}
                    />
                </label>
                {error && (
                    <p role="alert" className="text-error">
                        {error}
                    </p>
                )}
                <button type="submit" className="btn btn-outline btn-sm h-auto whitespace-normal py-2">
                    Retry start with restored settings
                </button>
            </form>
        </details>
    );
}

export function CaptureSummary({
    session,
    stale,
    stopAction,
}: {
    session: BrowserCaptureSession;
    stale: boolean;
    stopAction: ReactNode;
}) {
    const active = browserCaptureActive(session);
    return (
        <div className="min-w-0 space-y-3">
            <div className="ff-capture-summary">
                <div className="min-w-0 flex-1 space-y-2">
                    <h3 className="font-semibold text-lg break-words">{captureOrigin(session.target_url)}</h3>
                    <WorkProgress
                        observe={false}
                        label={
                            stale
                                ? "Showing saved browser state"
                                : session.finalization_pending
                                  ? settlementWarning
                                  : browserCaptureLabels[session.status]
                        }
                        phase={
                            stale
                                ? "unknown"
                                : session.finalization_pending
                                  ? "error"
                                  : session.status === "starting" || session.status === "flushing"
                                    ? "transition"
                                    : active
                                      ? "active"
                                      : session.status === "completed"
                                        ? "finished"
                                        : "error"
                        }
                        since={session.started_at || session.created_at}
                        until={session.completed_at}
                        asOf={stale || (!active && !session.completed_at) ? session.updated_at : undefined}
                        timingLabel={session.started_at ? "Since browser start" : "Since requested"}
                        updatedAt={session.updated_at}
                    />
                </div>
                {stopAction}
            </div>
            {stale ? (
                <p className="text-sm">
                    Last saved status: {browserCaptureLabels[session.status]}. The current browser state is not
                    confirmed.
                </p>
            ) : (
                session.status === "running" && (
                    <p className="text-sm">
                        Chrome has started and recording is active. The target page may still be loading.
                    </p>
                )
            )}
            {session.finalization_pending && (
                <p role="status" className="text-sm text-warning">
                    Final session state has not been confirmed as saved. Recording is not fully settled.
                </p>
            )}
            <dl className="ff-process-metrics">
                <div>
                    <dt>Confirmed saves</dt>
                    <dd>{session.stats.saved.toLocaleString()}</dd>
                </div>
                <div>
                    <dt>Blocked requests</dt>
                    <dd>{session.stats.blocked.toLocaleString()}</dd>
                </div>
            </dl>
            {(session.partial || session.stats.failed > 0 || session.stats.truncated > 0) && (
                <p role="status" className="text-sm text-warning">
                    This capture is incomplete or contains truncated data. Saved recordings remain available; counts do
                    not imply complete site coverage.
                </p>
            )}
            {session.reason && <p className="text-sm">Session reason: {captureReasonLabel(session.reason)}</p>}
            {!!session.last_blocked_reason && (
                <p className="text-sm">Last blocked reason: {captureReasonLabel(session.last_blocked_reason)}</p>
            )}
            {!!session.last_blocked_origin && (
                <p className="text-sm break-words">
                    Blocked origin: <code className="break-all">{captureOrigin(session.last_blocked_origin)}</code>. To
                    allow it, stop this session and include it in a new session's allowlist.
                </p>
            )}
            <details className="text-sm">
                <summary className="cursor-pointer py-2">Session details</summary>
                <div className="space-y-2 pb-2">
                    <p className="break-all">Target: {session.target_url}</p>
                    <p className="break-all">
                        Session ID: <code>{session.id}</code>
                    </p>
                    <p className="font-medium">Allowed origins</p>
                    <ul className="space-y-1">
                        {session.allowed_origins.map((origin) => (
                            <li key={origin} className="font-mono break-all">
                                {captureOrigin(origin)}
                            </li>
                        ))}
                    </ul>
                    <p>To change the allowlist, stop this session and start a new one.</p>
                    <dl className="flex flex-wrap gap-x-6 gap-y-2">
                        {(Object.keys(detailCounters) as Array<keyof typeof detailCounters>).map((key) => (
                            <div key={key}>
                                <dt className="inline">{detailCounters[key]}: </dt>
                                <dd className="inline font-semibold tabular-nums">
                                    {session.stats[key].toLocaleString()}
                                </dd>
                            </div>
                        ))}
                    </dl>
                    <dl className="flex flex-wrap gap-x-6 gap-y-2">
                        <div>
                            <dt className="inline">Browser exit: </dt>
                            <dd className="inline">{session.process_exited ? "Confirmed" : "Not confirmed"}</dd>
                        </div>
                        <div>
                            <dt className="inline">Temporary profile removed: </dt>
                            <dd className="inline">{session.profile_removed ? "Confirmed" : "Not confirmed"}</dd>
                        </div>
                    </dl>
                </div>
            </details>
        </div>
    );
}

export function CaptureRecordings({ session }: { session: BrowserCaptureSession }) {
    const [offset, setOffset] = useState(0);
    const active = browserCaptureActive(session);
    const records = useBrowserCaptureRecordings(session.id, offset, active, true);
    return (
        <section aria-label="Browser session recordings" className="min-w-0 space-y-2">
            <div className="flex flex-wrap items-center justify-between gap-2">
                <h4 className="font-semibold text-sm">Saved session recordings</h4>
                <button
                    type="button"
                    className="btn btn-ghost btn-xs"
                    disabled={records.isFetching}
                    onClick={() => {
                        void records.refetch();
                    }}
                >
                    Refresh session recordings
                </button>
            </div>
            {records.isPending && (
                <p role="status" className="text-sm">
                    Loading session recordings…
                </p>
            )}
            {records.error && (
                <p role="alert" className="text-sm">
                    Session recordings could not be refreshed. Retrying this page does not send a Stop command.
                </p>
            )}
            {!records.error &&
                records.data &&
                (records.data.items.length ? (
                    <ul className="space-y-2 text-sm">
                        {records.data.items.map((row) => (
                            <li
                                key={row.id}
                                className="flex flex-wrap items-center justify-between gap-2 min-w-0 border-b border-base-300 pb-2"
                            >
                                <div className="min-w-0">
                                    {row.recording_id ? (
                                        <Link
                                            to={`/recordings/${row.recording_id}`}
                                            className="link link-primary break-all"
                                        >
                                            {row.method || "HTTP"}{" "}
                                            {row.origin ? captureOrigin(row.origin) : "Saved recording"}
                                            {row.path || ""}
                                            <span className="font-mono text-xs"> · {row.recording_id.slice(0, 8)}</span>
                                        </Link>
                                    ) : (
                                        <span>Recording removed; saved session membership remains.</span>
                                    )}
                                    <span className="block text-xs opacity-75">
                                        {row.response_status ? `HTTP ${row.response_status} · ` : ""}
                                        {row.body_truncated ? "Truncated · " : ""}
                                        {formatDateTime(row.created_at)}
                                    </span>
                                </div>
                                {row.recording_id && !active && (
                                    <Link
                                        to={`/campaigns/new?recording_id=${encodeURIComponent(row.recording_id)}`}
                                        className="btn btn-outline btn-sm"
                                    >
                                        Use in a campaign
                                    </Link>
                                )}
                            </li>
                        ))}
                    </ul>
                ) : (
                    <p className="text-sm opacity-75">No saved recordings on this page.</p>
                ))}
            <nav aria-label="Browser recording pages">
                <Pagination
                    offset={offset}
                    limit={BROWSER_CAPTURE_PAGE_SIZE}
                    hasMore={!records.error && !records.isFetching && !!records.data?.has_more}
                    onPageChange={setOffset}
                />
            </nav>
        </section>
    );
}

export function BrowserCaptureHistory({
    history,
    selectedID,
    select,
    effectiveSession,
    offset,
    setOffset,
}: {
    history: {
        data: { items: BrowserCaptureSession[]; has_more: boolean } | undefined;
        error: Error | null;
        isPending: boolean;
        isFetching: boolean;
        onRefresh: () => void;
    };
    selectedID: string;
    select: (id: string) => void;
    effectiveSession: (session: BrowserCaptureSession) => BrowserCaptureSession;
    offset: number;
    setOffset: (offset: number) => void;
}) {
    return (
        <details className="min-w-0">
            <summary className="font-semibold text-sm cursor-pointer py-2">Saved browser sessions</summary>
            <div className="space-y-3 mt-2">
                <button
                    type="button"
                    className="btn btn-ghost btn-sm"
                    disabled={history.isFetching}
                    onClick={() => {
                        void history.onRefresh();
                    }}
                >
                    Refresh browser history
                </button>
                {history.isPending && (
                    <p role="status" className="text-sm">
                        Loading saved browser sessions…
                    </p>
                )}
                {history.error && (
                    <p role="alert" className="text-sm">
                        Browser history could not be read. Refresh this page of history; no browser will be started.
                    </p>
                )}
                {!history.error &&
                    history.data &&
                    (history.data.items.length ? (
                        <ul className="space-y-2">
                            {history.data.items.map(effectiveSession).map((row) => (
                                <li key={row.id}>
                                    <button
                                        type="button"
                                        aria-label={`${captureOrigin(row.target_url)} ${browserCaptureLabels[row.status]} ${row.id}`}
                                        aria-pressed={selectedID === row.id}
                                        className="w-full text-left rounded-box border border-base-300 p-2 min-w-0 text-sm"
                                        onClick={() => select(row.id)}
                                    >
                                        <span className="block font-medium break-all">
                                            {captureOrigin(row.target_url)}
                                        </span>
                                        <span className="block">
                                            {browserCaptureLabels[row.status]}
                                            {row.partial ? " · Incomplete" : ""} · {row.stats.saved.toLocaleString()}{" "}
                                            saved
                                        </span>
                                        <span className="block text-xs opacity-75 break-all">
                                            {formatDateTime(row.created_at)} · {row.id}
                                        </span>
                                    </button>
                                </li>
                            ))}
                        </ul>
                    ) : (
                        <p className="text-sm opacity-75">No saved browser sessions on this page.</p>
                    ))}
                <nav aria-label="Browser session pages">
                    <Pagination
                        offset={offset}
                        limit={BROWSER_CAPTURE_PAGE_SIZE}
                        hasMore={!history.error && !history.isFetching && !!history.data?.has_more}
                        onPageChange={setOffset}
                    />
                </nav>
            </div>
        </details>
    );
}
