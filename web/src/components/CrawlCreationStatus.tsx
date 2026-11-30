import { operationActive } from "@/api/campaignCommands";
import { creationErrorMessage, type CreationAttempt } from "@/hooks/resourceCreation";
import { ActionError } from "./ActionError";

interface Props {
    attempt?: CreationAttempt | null;
    isPending: boolean;
    hasDraft: boolean;
    error: Error | null;
    crawlId?: string;
    onRetry: () => void;
    onNewAttempt: () => void;
    onPause: () => void;
}

// A completed start operation identifies a job; only job status describes execution.
export function CrawlCreationStatus({
    attempt,
    isPending,
    hasDraft,
    error,
    crawlId,
    onRetry,
    onNewAttempt,
    onPause,
}: Props) {
    if (!attempt) return null;
    const receipt = attempt.receipt;
    const failed = receipt?.status === "FAILED" || receipt?.status === "INTERRUPTED";
    return (
        <section aria-label="Crawl start attempt" className="border border-base-300 rounded-box p-3 space-y-3 text-sm">
            <p role="status">
                {crawlId
                    ? "Crawl job ready. Follow its execution status above."
                    : !receipt
                      ? isPending
                          ? "Submitting crawl start…"
                          : "Crawl start acceptance is unknown."
                      : operationActive(receipt)
                        ? `Crawl start accepted (${receipt.status}). Waiting for its job.`
                        : receipt.status === "COMPLETED"
                          ? "Start operation completed. Loading the crawl job is a separate step."
                          : `Crawl start ${receipt.status === "FAILED" ? "failed" : "was interrupted"}.`}
            </p>
            <ActionError error={error} action="Start crawl" />
            {failed && !error && (
                <p role="alert">
                    {creationErrorMessage(receipt.error_code, "start_crawl")} {receipt.error_code}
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
                    The original settings are no longer in memory. Check existing crawl jobs before beginning a new
                    attempt.
                </p>
            )}
            {receipt?.resource_id && !crawlId && (
                <p className="text-xs break-all">
                    Reserved crawl ID: {receipt.resource_id}. This ID alone does not confirm a running crawl.
                </p>
            )}
            {isPending ? (
                <button type="button" className="btn btn-outline btn-sm" onClick={onPause}>
                    Pause checking crawl start
                </button>
            ) : (
                <div className="space-y-2">
                    {!crawlId && !failed && (receipt || hasDraft) && (
                        <button type="button" className="btn btn-primary btn-sm" onClick={onRetry}>
                            {receipt ? "Continue checking crawl start" : "Retry same crawl attempt"}
                        </button>
                    )}
                    <p>
                        A new attempt uses a new key and may start another crawl. Previously accepted work continues
                        independently. Pausing checks does not stop a crawl.
                    </p>
                    <button type="button" className="btn btn-outline btn-sm" onClick={onNewAttempt}>
                        Edit as a new crawl attempt
                    </button>
                </div>
            )}
        </section>
    );
}
