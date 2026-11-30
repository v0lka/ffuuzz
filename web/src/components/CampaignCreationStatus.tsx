import { Link } from "react-router-dom";
import { creationErrorMessage, type CreationAttempt } from "@/hooks/campaignCreation";
import { operationActive } from "@/api/campaignCommands";
import { ActionError } from "./ActionError";

interface Props {
    attempt?: CreationAttempt | null;
    isPending: boolean;
    hasDraft: boolean;
    error: Error | null;
    campaignId?: string;
    onRetry: () => void;
    onNewAttempt: () => void;
    onPause: () => void;
}

export function CampaignCreationStatus({
    attempt,
    isPending,
    hasDraft,
    error,
    campaignId,
    onRetry,
    onNewAttempt,
    onPause,
}: Props) {
    if (!attempt) return null;
    const receipt = attempt.receipt;
    const failed = receipt?.status === "FAILED" || receipt?.status === "INTERRUPTED";
    return (
        <section
            aria-label="Campaign creation attempt"
            className="border border-base-300 rounded-box p-3 space-y-3 text-sm"
        >
            <p role="status">
                {campaignId
                    ? "Campaign created."
                    : !receipt
                      ? isPending
                          ? "Submitting campaign creation…"
                          : "Creation acceptance is unknown."
                      : operationActive(receipt)
                        ? `Campaign creation accepted (${receipt.status}). Waiting for completion.`
                        : receipt.status === "COMPLETED"
                          ? isPending
                              ? "Creation completed. Loading the campaign."
                              : "Creation completed. Continue checking to load the campaign."
                          : `Campaign creation ${receipt.status === "FAILED" ? "failed" : "was interrupted"}.`}
            </p>
            {campaignId && (
                <Link className="link" to={`/campaigns/${encodeURIComponent(campaignId)}`}>
                    Open created campaign
                </Link>
            )}
            {error && <ActionError error={error} action="Create campaign" />}
            {failed && !error && (
                <p role="alert">
                    {creationErrorMessage(receipt.error_code)} {receipt.error_code}
                </p>
            )}
            <p className="text-xs break-all">
                Attempt: <code>{attempt.key}</code>
                {receipt && (
                    <>
                        {" "}
                        · Operation: <code>{receipt.id}</code>
                    </>
                )}
            </p>
            {!attempt.persistent && <p>Keep this page open: this browser could not save the attempt identity.</p>}
            {!hasDraft && !receipt && (
                <p>
                    The original draft is no longer in memory. Check existing campaigns before beginning a new attempt.
                </p>
            )}
            {receipt?.resource_id && !campaignId && (
                <p className="text-xs break-all">
                    Reserved campaign ID: {receipt.resource_id}. This ID alone does not confirm creation.
                </p>
            )}
            {isPending ? (
                <button type="button" className="btn btn-outline btn-sm" onClick={onPause}>
                    Pause checking
                </button>
            ) : (
                !campaignId && (
                    <div className="space-y-2">
                        {!failed && (receipt || hasDraft) && (
                            <button type="button" className="btn btn-primary btn-sm" onClick={onRetry}>
                                {receipt ? "Continue checking creation" : "Retry same creation attempt"}
                            </button>
                        )}
                        <p>
                            A new attempt uses a new key and may create another campaign. Any previously accepted work
                            continues independently.
                        </p>
                        <button type="button" className="btn btn-outline btn-sm" onClick={onNewAttempt}>
                            Edit as a new attempt
                        </button>
                    </div>
                )
            )}
        </section>
    );
}
