import { AlertTriangle } from "lucide-react";
import { useCaptureStatus } from "@/hooks/captureStatus";
import { captureFailureReasonValues, type CaptureFailureReason } from "@/types/control-api.generated";
import { TimeAgo } from "./TimeAgo";

// Public reason labels never interpolate server errors, URLs or storage details.
const reasonLabels: Record<CaptureFailureReason, string> = {
    admission_timeout: "Recorder busy",
    write_timeout: "Saving took too long",
    canceled: "Saving canceled",
    storage_limit: "Storage limit reached",
    invalid_record: "Record could not be processed",
    closed: "Recorder closed",
    write_error: "Saving was not confirmed",
};

export function CaptureStatus({ compact = false }: { compact?: boolean }) {
    const status = useCaptureStatus();
    const snapshot = status.data?.available ? status.data : undefined;
    // Keep proxy warnings visible in the library even while its catalogue is empty or filtered.
    if (compact && !status.error && !(snapshot && snapshot.failed > 0)) return null;

    return (
        <section
            aria-label="Main proxy capture"
            className="ff-capture border border-base-300 rounded-box p-3 space-y-2 min-w-0"
        >
            <div className="flex items-center justify-between flex-wrap gap-2">
                <h2 className="font-semibold text-sm">Main proxy capture</h2>
                <button
                    type="button"
                    className="btn btn-xs btn-ghost"
                    disabled={status.refreshDisabled}
                    onClick={status.refresh}
                >
                    Refresh capture status
                </button>
            </div>
            <p className="text-xs opacity-70">
                Traffic through the main proxy, independent of list filters. Test-browser sessions, imports and crawler
                recordings are excluded. Counts restart with the recorder.
            </p>

            {/* Read failures retain the last acknowledged snapshot and never imply zero failures. */}
            {status.error && (
                <p role="status" className="text-sm text-warning">
                    {snapshot
                        ? "Capture status could not be refreshed. Showing the last available snapshot."
                        : "Capture status could not be loaded. Recording health is unknown."}
                </p>
            )}
            {!status.data && !status.error && (
                <p role="status" className="text-sm">
                    Checking capture status…
                </p>
            )}
            {status.data?.available === false && (
                <p role="status" className="text-sm">
                    Capture status is unavailable for this server.
                </p>
            )}

            {/* Confirmed operations and unconfirmed outcomes remain separate from durability. */}
            {snapshot && (
                <>
                    <dl className="ff-process-metrics">
                        {[
                            ["Attempted", snapshot.attempted],
                            ["Confirmed saves", snapshot.saved],
                            ["Saving now", snapshot.in_flight],
                            ["Unconfirmed", snapshot.failed],
                        ].map(([label, value]) => (
                            <div key={label}>
                                <dt className="text-xs opacity-70">{label}</dt>
                                <dd className="text-lg font-semibold tabular-nums">{value}</dd>
                            </div>
                        ))}
                    </dl>
                    <p className="text-xs opacity-70">
                        Counting since <TimeAgo date={snapshot.since} />. Confirmed saves acknowledge the write
                        operation; they do not guarantee permanent retention.
                    </p>
                    {snapshot.failed > 0 && (
                        <div role="alert" className="alert alert-warning items-start text-sm">
                            <AlertTriangle size={18} aria-hidden="true" />
                            <div className="space-y-1 min-w-0">
                                <p className="font-semibold">
                                    {snapshot.failed} capture {snapshot.failed === 1 ? "save is" : "saves are"}{" "}
                                    unconfirmed
                                </p>
                                <p>
                                    Some traffic may be missing from recordings. A save may have completed without
                                    confirmation, so this is not a count of proven losses.
                                </p>
                                <ul className="flex flex-wrap gap-x-4 gap-y-1">
                                    {captureFailureReasonValues
                                        .filter((reason) => snapshot.failures[reason] > 0)
                                        .map((reason) => (
                                            <li key={reason}>
                                                {reasonLabels[reason]}: {snapshot.failures[reason]}
                                            </li>
                                        ))}
                                </ul>
                                {snapshot.last_failure_at && (
                                    <p className="text-xs">
                                        Last unconfirmed save <TimeAgo date={snapshot.last_failure_at} />
                                        {snapshot.last_failure_reason
                                            ? ` · ${reasonLabels[snapshot.last_failure_reason]}`
                                            : ""}
                                        .
                                    </p>
                                )}
                            </div>
                        </div>
                    )}
                </>
            )}
        </section>
    );
}
