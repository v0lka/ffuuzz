import {
    RestoreBrowserStart,
    CaptureSummary,
    CaptureRecordings,
    BrowserCaptureHistory,
    settlementWarning,
} from "./BrowserCapturePanels";
import { isUUID } from "@/utils/id";
import { useEffect, useRef, useState } from "react";
import { useSearchParams } from "react-router-dom";
import { ExternalLink, RefreshCw, Square } from "lucide-react";
import { ApiClientError } from "@/api/client";
import {
    useBrowserAvailability,
    useBrowserCaptureCommands,
    useBrowserCaptureHistory,
    useBrowserCaptureSession,
    useReconcileBrowserCapture,
} from "@/hooks/browserCapture";
import { useCommandNavigation } from "@/hooks/useCommandNavigation";
import { browserCaptureActive, browserCaptureLabels, type BrowserCaptureSession } from "@/types/browserCapture";
import {
    browserAvailabilityMessage,
    browserCaptureDraft,
    browserCommandMessage,
    captureOrigin,
    isMissingBrowserCapture,
} from "@/utils/browserCapture";

export function BrowserCapture({ standalone = false, visible = true }: { standalone?: boolean; visible?: boolean }) {
    const commands = useBrowserCaptureCommands();
    const captureNavigation = useCommandNavigation();
    const [params, setParams] = useSearchParams();
    const parameter = params.get("browser_session") || "";
    const openFromLink = params.get("capture") === "browser";
    const selectedID = (parameter || commands.attempt?.id || "").toLowerCase();
    const [controlsExpanded, setExpanded] = useState(!!selectedID || openFromLink);
    const expanded = standalone || controlsExpanded;
    const observing = expanded && visible;
    const hiddenSession = useRef("");
    useEffect(() => {
        if (openFromLink || (parameter && parameter.toLowerCase() !== hiddenSession.current)) setExpanded(true);
    }, [openFromLink, parameter]);
    const [target, setTarget] = useState("");
    const [origins, setOrigins] = useState("");
    const [formError, setFormError] = useState("");
    const [offset, setOffset] = useState(0);
    const availability = useBrowserAvailability(observing);
    const history = useBrowserCaptureHistory(offset, observing);
    const selected = useBrowserCaptureSession(selectedID, observing || !!commands.attempt);
    const owned = useBrowserCaptureSession(commands.attempt?.id || "", !!commands.attempt);
    // An exact 404 supersedes the previous snapshot without discarding its receipt.
    const ownedMissing = isMissingBrowserCapture(owned.error);
    useReconcileBrowserCapture(ownedMissing ? undefined : owned.data);
    const session = isMissingBrowserCapture(selected.error) ? undefined : selected.data;
    const sending = commands.attempt?.phase === "sending";
    const uncertain = commands.attempt?.phase === "unknown";
    const ownerBusy =
        !!commands.attempt &&
        (sending ||
            uncertain ||
            (commands.attempt.phase === "accepted" && !owned.data) ||
            browserCaptureActive(owned.data));
    const effectiveSession = (row: BrowserCaptureSession) =>
        row.id === owned.data?.id ? owned.data : row.id === session?.id ? session : row;
    const visibleActive =
        history.data?.items.some((row) => browserCaptureActive(effectiveSession(row))) || browserCaptureActive(session);
    const canStart =
        availability.data?.available === true &&
        !availability.error &&
        !availability.isFetching &&
        !ownerBusy &&
        !visibleActive;
    const canStop = !!session && ["starting", "running", "stopping", "flushing"].includes(session.status);
    const missingReceipt = commands.attempt?.phase === "accepted" && owned.fetchStatus === "idle" && ownedMissing;
    const select = (id: string) => {
        const next = new URLSearchParams(params);
        next.set("browser_session", id);
        setParams(next, { preventScrollReset: true });
        setExpanded(true);
    };

    // A terminal process failure can make this runtime unavailable for new launches.
    const terminalID =
        session && !["starting", "running", "stopping", "flushing"].includes(session.status) ? session.id : "";
    const refetchAvailability = availability.refetch;
    useEffect(() => {
        if (terminalID) void refetchAvailability({ cancelRefetch: false });
    }, [terminalID, refetchAvailability]);

    // Opening Traffic can discover existing work; it never launches a browser.
    useEffect(() => {
        if (!visible || selectedID) return;
        const active = history.data?.items.find(browserCaptureActive);
        if (active) {
            const next = new URLSearchParams(params);
            next.set("browser_session", active.id);
            setParams(next, { preventScrollReset: true });
        }
    }, [visible, selectedID, history.data, params, setParams]);

    const chromeSetup = (
        <>
            <p className="text-sm">
                Uses installed Google Chrome with a separate temporary profile. Captures HTTP(S) for allowed origins;
                WebSocket messages are excluded.
            </p>
            <div className="flex flex-wrap items-center gap-2">
                <button
                    type="button"
                    className="btn btn-ghost btn-sm"
                    disabled={availability.isFetching}
                    onClick={() => {
                        void availability.refetch();
                    }}
                >
                    <RefreshCw size={14} aria-hidden="true" />
                    Check Chrome
                </button>
                <p role="status" className="text-sm flex-1 min-w-48">
                    {availability.isPending
                        ? "Checking installed Chrome…"
                        : availability.error
                          ? "Chrome availability could not be checked. Restore the connection and check again."
                          : availability.data?.available
                            ? "Installed Chrome is available."
                            : browserAvailabilityMessage(availability.data?.code)}
                </p>
            </div>
        </>
    );
    const refreshAction = (
        <button
            type="button"
            className="btn btn-ghost btn-sm"
            disabled={selected.isFetching}
            onClick={() => {
                void selected.refetch();
            }}
        >
            Refresh browser session
        </button>
    );
    const stopAction = canStop && session && (
        <button
            type="button"
            className="btn btn-error btn-sm h-auto min-h-8 py-2 whitespace-normal"
            disabled={sending || (!!commands.attempt && commands.attempt.id !== session.id && ownerBusy)}
            onClick={() => {
                void commands.stop(session.id).catch((error) => setFormError(browserCommandMessage(error)));
            }}
        >
            <Square size={14} aria-hidden="true" />
            Stop recording and close browser
        </button>
    );

    return (
        <section
            aria-label="Test browser"
            className={
                standalone
                    ? "ff-flat-form min-w-0 space-y-3"
                    : "border border-base-300 rounded-box p-3 min-w-0 space-y-3"
            }
        >
            {!standalone && (
                <div className="flex flex-wrap items-start justify-between gap-3">
                    <div className="min-w-0">
                        <h2 className="font-semibold">Test browser</h2>
                        <p className="text-xs opacity-75 mt-1">
                            Browse a site yourself and save its HTTP(S) traffic in a separate session.
                        </p>
                    </div>
                    <button
                        type="button"
                        className="btn btn-outline btn-sm"
                        aria-expanded={expanded}
                        onClick={() => {
                            hiddenSession.current = expanded ? selectedID : "";
                            setExpanded((value) => !value);
                            if (expanded && openFromLink) {
                                const next = new URLSearchParams(params);
                                next.delete("capture");
                                setParams(next, { replace: true, preventScrollReset: true });
                            }
                        }}
                    >
                        <ExternalLink size={15} aria-hidden="true" />
                        {expanded ? "Hide browser controls" : "Configure browser capture"}
                    </button>
                </div>
            )}
            {!expanded && (session || commands.attempt) && (
                <div className="space-y-2 text-sm">
                    <p>
                        {sending
                            ? "Waiting for command acknowledgement"
                            : uncertain
                              ? "Command outcome is not confirmed"
                              : selected.error
                                ? "Showing saved browser state"
                                : session?.finalization_pending
                                  ? settlementWarning
                                  : session
                                    ? browserCaptureLabels[session.status]
                                    : "Browser session state not confirmed"}{" "}
                        · <code className="break-all">{sending || uncertain ? commands.attempt!.id : selectedID}</code>
                    </p>
                    <p className="text-xs opacity-75">
                        {canStop || sending || uncertain
                            ? "Hiding controls or leaving this page does not stop recording. Open controls to check or stop the session."
                            : "Open controls to inspect the saved session and its recordings."}
                    </p>
                </div>
            )}
            {expanded && (
                <div className="space-y-4 min-w-0">
                    {!session && chromeSetup}
                    {!session && (sending || uncertain) && (
                        <p className="text-xs opacity-75">
                            Hiding controls or leaving this page does not stop recording. Check the command session to
                            verify its state.
                        </p>
                    )}
                    {!!parameter && !isUUID(parameter) && (
                        <p role="alert" className="text-sm">
                            The browser session ID in this link is invalid.
                        </p>
                    )}
                    {missingReceipt && (
                        <div className="border-l-2 border-primary pl-3 text-sm space-y-2">
                            <p>
                                The saved command receipt refers to a session missing from this server. You can forget
                                the receipt in this tab.
                            </p>
                            <button
                                type="button"
                                className="btn btn-sm"
                                onClick={async () => {
                                    if (!(await commands.forgetMissingReceipt())) return;
                                    if (parameter.toLowerCase() === commands.attempt?.id) {
                                        const next = new URLSearchParams(params);
                                        next.delete("browser_session");
                                        setParams(next, { replace: true, preventScrollReset: true });
                                    }
                                }}
                            >
                                Forget missing receipt
                            </button>
                        </div>
                    )}
                    {commands.attempt &&
                        (commands.attempt.phase !== "accepted" ||
                            commands.attempt.id !== selectedID ||
                            !commands.attempt.persistent) && (
                            <div className="border-l-2 border-primary pl-3 text-sm space-y-2">
                                <p role="status">
                                    {sending
                                        ? "Waiting for command acknowledgement…"
                                        : uncertain
                                          ? "Command outcome is not confirmed."
                                          : commands.attempt.phase === "rejected"
                                            ? "Start was rejected; review settings or the active session."
                                            : "Last command acknowledged."}{" "}
                                    Session <code className="break-all">{commands.attempt.id}</code>
                                </p>
                                {commands.attempt.message && <p>{commands.attempt.message}</p>}
                                {commands.attempt.id !== selectedID && (
                                    <button
                                        type="button"
                                        className="btn btn-sm"
                                        onClick={() => select(commands.attempt!.id)}
                                    >
                                        View owned session
                                    </button>
                                )}
                                {!commands.attempt.persistent && (
                                    <p className="text-warning">
                                        This browser cannot retain command ownership across reloads. Keep this page open
                                        and copy the session ID before leaving.
                                    </p>
                                )}
                                {uncertain && (
                                    <>
                                        <p>
                                            The browser may already be running or closing. Refresh this session before
                                            retrying; a new ID will not be created.
                                        </p>
                                        <div className="flex flex-wrap gap-2">
                                            <button
                                                className="btn btn-sm"
                                                type="button"
                                                disabled={owned.isFetching}
                                                onClick={() => {
                                                    select(commands.attempt!.id);
                                                    void owned.refetch();
                                                }}
                                            >
                                                Check command session
                                            </button>
                                            {commands.attempt.command === "start" && commands.hasDraft && (
                                                <button
                                                    className="btn btn-sm"
                                                    type="button"
                                                    onClick={() => {
                                                        void commands.retryStart().catch(() => {});
                                                    }}
                                                >
                                                    Retry same start
                                                </button>
                                            )}
                                            <button
                                                className="btn btn-outline btn-sm"
                                                type="button"
                                                onClick={() => {
                                                    void commands
                                                        .stop(commands.attempt!.id)
                                                        .catch((error) => setFormError(browserCommandMessage(error)));
                                                }}
                                            >
                                                Stop owned session
                                            </button>
                                        </div>
                                        {commands.attempt.command === "start" && !commands.hasDraft && (
                                            <>
                                                <p>
                                                    Original start settings are no longer in memory. Reloading never
                                                    starts Chrome automatically. Check this same session first; if it is
                                                    still absent, restore the original settings to retry with the same
                                                    ID.
                                                </p>
                                                <RestoreBrowserStart onSubmit={commands.retryStart} />
                                            </>
                                        )}
                                    </>
                                )}
                            </div>
                        )}
                    {!!selectedID && isUUID(selectedID) && (
                        <section
                            aria-label="Selected browser session"
                            className={`ff-process-card bg-base-200 border border-base-300 rounded-box p-3 min-w-0 space-y-3${browserCaptureActive(session) && !session?.finalization_pending && !selected.error ? " is-working" : ""}`}
                        >
                            {!session && (
                                <div className="flex flex-wrap items-center justify-between gap-2">
                                    <h3 className="font-semibold">Browser session</h3>
                                    {refreshAction}
                                    <p className="w-full font-mono text-xs break-all">{selectedID}</p>
                                </div>
                            )}
                            {selected.isPending && (
                                <p role="status" className="text-sm">
                                    Loading saved session…
                                </p>
                            )}
                            {selected.error && !sending && (
                                <p role="alert" className="text-sm">
                                    {selected.error instanceof ApiClientError && selected.error.status === 404
                                        ? commands.attempt?.phase === "rejected" && commands.attempt.id === selectedID
                                            ? "Start was rejected and no saved session was found for this ID. Review the settings before a new attempt."
                                            : "This session was not found. An earlier start response may still be unresolved; keep its ID when retrying."
                                        : "The session could not be refreshed. Showing any saved state; the current browser state is unknown."}
                                </p>
                            )}
                            {session && (
                                <>
                                    <CaptureSummary
                                        session={session}
                                        stale={!!selected.error}
                                        stopAction={stopAction}
                                    />
                                    {refreshAction}
                                    {(canStop || sending || uncertain) && (
                                        <p className="text-xs opacity-75">
                                            Hiding controls or leaving this page does not stop recording. Use Stop
                                            recording and close browser to finish.
                                        </p>
                                    )}
                                    {!canStop && (!session.process_exited || !session.profile_removed) && (
                                        <p role="status" className="text-sm text-warning">
                                            Process exit or profile cleanup was not confirmed for this saved session.
                                            FFUUZZ cannot take control of an unknown historical browser process.
                                        </p>
                                    )}
                                    <CaptureRecordings key={session.id} session={session} />
                                </>
                            )}
                        </section>
                    )}
                    {session &&
                        (availability.data?.available && !availability.error ? (
                            <details className="text-sm">
                                <summary className="cursor-pointer py-2">Chrome setup</summary>
                                <div className="space-y-2">{chromeSetup}</div>
                            </details>
                        ) : (
                            <div className="space-y-2">{chromeSetup}</div>
                        ))}
                    <details open={!ownerBusy && !visibleActive} className="min-w-0">
                        <summary className="font-semibold text-sm cursor-pointer py-2">Start a new recording</summary>
                        <form
                            className="space-y-3 mt-2"
                            onSubmit={(event) => {
                                event.preventDefault();
                                setFormError("");
                                if (!canStart) return;
                                try {
                                    const draft = browserCaptureDraft(target, origins);
                                    const canSelect = captureNavigation();
                                    void commands
                                        .start(draft)
                                        .then((value) => {
                                            if (canSelect()) select(value.id);
                                        })
                                        .catch(() => {});
                                } catch (error) {
                                    setFormError(
                                        error instanceof Error ? error.message : "Review the browser settings.",
                                    );
                                }
                            }}
                        >
                            <fieldset
                                disabled={ownerBusy || visibleActive || sending}
                                className="ff-row-fields min-w-0"
                            >
                                <label className="text-sm min-w-0">
                                    Target URL
                                    <input
                                        type="url"
                                        required
                                        aria-label="Test browser target URL"
                                        className="input input-bordered w-full mt-1"
                                        placeholder="https://your-site.example/"
                                        value={target}
                                        onChange={(event) => setTarget(event.target.value)}
                                        onBlur={() => {
                                            if (!origins.trim()) {
                                                const origin = captureOrigin(target);
                                                if (origin !== "Unavailable origin") setOrigins(origin);
                                            }
                                        }}
                                        autoComplete="off"
                                    />
                                </label>
                                <label className="text-sm min-w-0">
                                    Allowed origins · one per line
                                    <textarea
                                        required
                                        aria-label="Test browser allowed origins"
                                        className="textarea textarea-bordered w-full mt-1"
                                        placeholder="https://your-site.example"
                                        value={origins}
                                        onChange={(event) => setOrigins(event.target.value)}
                                        autoComplete="off"
                                    />
                                </label>
                            </fieldset>
                            <p className="text-xs opacity-75">
                                Exact origins only: scheme, host and port, without paths or queries. Include the target
                                origin; redirects outside the allowlist are blocked.
                            </p>
                            <button type="submit" className="btn btn-primary btn-sm" disabled={!canStart}>
                                Open browser and start recording
                            </button>
                            <p className="text-xs opacity-75">
                                Saved requests remain independent examples, without an ordered replay scenario. Hiding
                                controls or leaving this page does not stop recording.
                            </p>
                            {(ownerBusy || visibleActive) && (
                                <p className="text-sm">Resolve or stop the existing session before starting another.</p>
                            )}
                        </form>
                    </details>
                    {formError && (
                        <p role="alert" className="text-sm text-error">
                            {formError}
                        </p>
                    )}
                    <BrowserCaptureHistory
                        history={{
                            data: history.data,
                            error: history.error,
                            isPending: history.isPending,
                            isFetching: history.isFetching,
                            onRefresh: () => {
                                void history.refetch();
                            },
                        }}
                        selectedID={selectedID}
                        select={select}
                        effectiveSession={effectiveSession}
                        offset={offset}
                        setOffset={setOffset}
                    />
                </div>
            )}
        </section>
    );
}
