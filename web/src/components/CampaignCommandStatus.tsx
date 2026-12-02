import { ApiClientError } from "@/api/client";
import { campaignCommandErrorMessage, type useCampaignCommand } from "@/hooks/campaignCommands";
import { RecordingKindRequiredNotice } from "./RecordingPurpose";

// Acceptance, command completion and campaign state are separate observations.
export function CampaignCommandStatus({
    action,
    command,
    campaignId,
}: {
    action: "Start" | "Stop" | "Repeat";
    command: ReturnType<typeof useCampaignCommand>;
    campaignId: string;
}) {
    const receipt = command.receipt;
    if (!command.attempt && !command.error) return null;
    const failed = receipt?.status === "FAILED" || receipt?.status === "INTERRUPTED";
    const apiError = command.error instanceof ApiClientError ? command.error : undefined;
    const rawCode = receipt?.error_code ?? apiError?.code;
    const code = rawCode && /^[A-Z][A-Z0-9_]{0,63}$/.test(rawCode) ? rawCode : undefined;
    return (
        <section
            aria-label={`${action} command`}
            className={`rounded-box border p-3 space-y-2 text-sm ${failed || command.error || command.observationError ? "border-warning" : "border-base-300"}`}
        >
            {receipt ? (
                <>
                    {receipt.status === "QUEUED" || receipt.status === "RUNNING" ? (
                        <p role="status">
                            {action} command accepted.{" "}
                            {action !== "Stop"
                                ? "Startup may still be preparing; Stop remains available."
                                : "Waiting for the stop command to finish."}
                        </p>
                    ) : receipt.status === "COMPLETED" ? (
                        <p role="status">
                            {action} command completed. The campaign's current status is shown separately above; a short
                            run may already have finished.
                        </p>
                    ) : (
                        <p role="alert">
                            {receipt.status === "INTERRUPTED"
                                ? `${action} command was interrupted. Check the current campaign status before trying again.`
                                : `${action} command failed. ${campaignCommandErrorMessage(code)}`}
                            {code && <> ({code})</>}
                        </p>
                    )}
                    <p className="text-xs break-all opacity-70">Command receipt: {receipt.id}</p>
                    {(command.observationError || command.observationPaused) && (
                        <div role="alert" className="space-y-2">
                            <p>
                                {command.observationError
                                    ? "Receipt updates could not be read."
                                    : "Automatic receipt updates are paused after several minutes."}{" "}
                                Accepted work continues independently. Resume checking to read its result.
                            </p>
                            <button
                                className="btn btn-outline btn-xs"
                                disabled={command.isObserving}
                                onClick={command.resume}
                            >
                                Resume {action.toLowerCase()} updates
                            </button>
                        </div>
                    )}
                </>
            ) : command.isSubmitting ? (
                <div className="space-y-2">
                    <p role="status">Sending {action.toLowerCase()} command. Waiting for acceptance.</p>
                    {/* Pausing the browser's wait never sends Stop or cancels accepted server work. */}
                    <button type="button" className="btn btn-outline btn-xs" onClick={command.cancelSubmission}>
                        Pause waiting for {action.toLowerCase()} receipt
                    </button>
                    <p className="text-xs opacity-70">
                        Pausing this wait does not cancel accepted work. Retry the same attempt to check its result.
                    </p>
                </div>
            ) : (
                <div className="space-y-2">
                    <p role="alert">
                        {code
                            ? campaignCommandErrorMessage(code)
                            : "Acceptance is unknown. The connection ended before a valid receipt was received."}
                        {code && <> ({code})</>} Retrying reuses this same attempt.
                        {apiError?.requestId && /^[A-Za-z0-9_-]{1,80}$/.test(apiError.requestId) && (
                            <> Request ID: {apiError.requestId}</>
                        )}
                    </p>
                    <button className="btn btn-outline btn-xs" onClick={() => command.mutate(campaignId)}>
                        Retry same {action.toLowerCase()} attempt
                    </button>
                </div>
            )}
            {code === "RECORDING_KIND_REQUIRED" && (
                <RecordingKindRequiredNotice campaignId={campaignId} error={command.error} />
            )}
            {command.attempt && !command.attempt.persistent && (
                <p role="alert">
                    This browser could not save the attempt for reload. Keep this tab open until its receipt is known.
                </p>
            )}
        </section>
    );
}
