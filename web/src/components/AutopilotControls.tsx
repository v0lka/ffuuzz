import type { useAutopilotCommand } from "@/hooks/autopilot";
import type { AutopilotSnapshot } from "@/types/autopilot";
import { autopilotResumeRequest, sameResumeExecution, useAutopilotResume } from "@/hooks/autopilotResume";

export type AutopilotCommandControl = ReturnType<typeof useAutopilotCommand>;
export function AutopilotCommandStatus({
    command,
    label,
    onRetry,
}: {
    command: AutopilotCommandControl;
    label: string;
    onRetry?: () => void;
}) {
    const attempt = command.attempt;
    if (!attempt) return null;
    return (
        <section aria-label={`${label} receipt`} className="text-sm space-y-2">
            {attempt.phase === "sending" && (
                <>
                    <p role="status">Waiting for the {label.toLowerCase()} receipt…</p>
                    <button type="button" className="btn btn-ghost btn-xs" onClick={command.pause}>
                        Pause waiting for {label.toLowerCase()} receipt
                    </button>
                </>
            )}
            {attempt.phase === "accepted" && (
                <p role="status">{label} accepted. The task status below describes execution.</p>
            )}
            {(attempt.phase === "unknown" || attempt.phase === "rejected") && <p role="alert">{attempt.error}</p>}
            {attempt.phase === "unknown" && (
                <>
                    <p className="text-xs opacity-70">
                        Acceptance is unknown. This retry keeps the original request and key.
                    </p>
                    <button
                        type="button"
                        className="btn btn-outline btn-sm"
                        onClick={
                            onRetry ??
                            (() => {
                                void command.retry().catch(() => {});
                            })
                        }
                    >
                        Retry same {label.toLowerCase()} attempt
                    </button>
                </>
            )}
        </section>
    );
}

const recoveryReasons: Record<string, string> = {
    ORCHESTRATION_INACTIVE: "Task execution needs to be restored.",
    STORAGE_UNAVAILABLE: "Saved task data is temporarily unavailable.",
    OUTCOME_UNKNOWN: "The outcome of earlier work is not confirmed. It will not be repeated automatically.",
    OWNERSHIP_LOST: "This process no longer owns task execution.",
    CAPACITY_LIMIT: "Execution could not continue because capacity is unavailable.",
    INVALID_STATE: "Execution needs a fresh task-state check.",
};
export function AutopilotStopFinalization({
    command,
    failure,
}: {
    command: AutopilotCommandControl;
    failure?: string;
}) {
    const reason = failure && failure !== "ORCHESTRATION_INACTIVE" ? recoveryReasons[failure] : undefined;
    return (
        <section aria-label="Stop finalization" className="text-sm space-y-2">
            <p role="status">Stop was accepted. {reason ?? "Finalization is pending."}</p>
            <button
                type="button"
                className="btn btn-sm btn-outline"
                disabled={command.pending || command.unknown}
                onClick={() => {
                    void command.finishStopping().catch(() => {});
                }}
            >
                Finish stopping
            </button>
        </section>
    );
}

export function AutopilotRecovery({ snapshot, blocked }: { snapshot: AutopilotSnapshot; blocked: boolean }) {
    const command = useAutopilotResume(snapshot.task.id);
    const attempt = command.attempt,
        execution = snapshot.execution;
    const paused = execution?.state === "paused" && snapshot.task.state === "running" && !snapshot.stop_requested;
    const body = autopilotResumeRequest(snapshot);
    const accepted = attempt?.phase === "accepted" && !!body && sameResumeExecution(attempt.body, body);
    const unavailable = blocked || snapshot.task.state !== "running" || snapshot.stop_requested;
    if (!paused && !attempt) return null;
    return (
        <section aria-label="Execution recovery" className="text-sm space-y-2">
            {paused && (
                <>
                    <p role="status">
                        Execution paused.{" "}
                        {execution.failure
                            ? recoveryReasons[execution.failure.code]
                            : "Saved task state remains available."}
                    </p>
                    {!body && <p>Recovery is not available for this saved state. Refresh the task or use Stop.</p>}
                    {body && (
                        <button
                            type="button"
                            className="btn btn-sm btn-primary"
                            disabled={unavailable || command.pending || attempt?.phase === "unknown" || accepted}
                            onClick={() => {
                                void command.submit().catch(() => {});
                            }}
                        >
                            Restore execution
                        </button>
                    )}
                </>
            )}
            {attempt?.phase === "sending" && (
                <>
                    <p role="status">Waiting for recovery acknowledgement…</p>
                    <button type="button" className="btn btn-ghost btn-xs" onClick={command.pause}>
                        Pause waiting for recovery
                    </button>
                </>
            )}
            {attempt?.phase === "accepted" && (!body || accepted) && (
                <p role="status">
                    Recovery accepted. Check the saved task status; this does not mean the task has finished.
                </p>
            )}
            {(attempt?.phase === "unknown" || attempt?.phase === "rejected") && <p role="alert">{attempt.error}</p>}
            {attempt?.phase === "unknown" && (
                <button
                    type="button"
                    className="btn btn-outline btn-sm"
                    disabled={unavailable}
                    onClick={() => {
                        void command.submit().catch(() => {});
                    }}
                >
                    Retry same recovery
                </button>
            )}
        </section>
    );
}
