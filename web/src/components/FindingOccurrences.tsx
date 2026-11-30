import { useState } from "react";
import { Link } from "react-router-dom";
import { useFindingOccurrences } from "@/hooks/campaignRuns";
import { FINDING_OCCURRENCE_PAGE_SIZE } from "@/api/findingOccurrences";
import { MAX_CAMPAIGN_RUN_OFFSET } from "@/api/campaignRuns";
import { ActionError } from "./ActionError";
import { Pagination } from "./Pagination";
import { formatDateTime } from "./TimeAgo";

// Unmounting this reader cancels pending HTTP and polling when the panel closes.
function ObservationHistory({ findingId, campaignId }: { findingId: string; campaignId: string }) {
    const [offset, setOffset] = useState(0);
    const history = useFindingOccurrences(findingId, campaignId, offset, true);
    return (
        <>
            <p className="text-sm opacity-70">
                These records link repeated observations to main campaign runs. They do not represent a new triage
                confirmation or a manual reproduction result.
            </p>
            <button
                type="button"
                className="btn btn-sm"
                disabled={history.isFetching}
                onClick={() => {
                    void history.refetch({ cancelRefetch: false });
                }}
            >
                Refresh run observations
            </button>
            {history.isLoading && <p role="status">Loading run observations…</p>}
            <ActionError
                error={history.error}
                action="Could not refresh run observations; retaining the last available page"
            />
            {history.isSuccess && !history.data.length && (
                <p className="text-sm opacity-70">
                    No run observations were recorded on this page. Older findings may have no run history.
                </p>
            )}
            <ul className="space-y-2">
                {history.data?.map((row) => (
                    <li key={row.run_id} className="space-y-1">
                        <Link
                            className="link link-primary font-mono text-xs break-all"
                            to={`/campaigns/${encodeURIComponent(row.campaign_id)}?campaign_run=${encodeURIComponent(row.run_id)}`}
                        >
                            {row.run_id}
                        </Link>
                        <span className="block text-xs opacity-70">
                            First observed in this run: {formatDateTime(row.first_seen_at)}
                        </span>
                    </li>
                ))}
            </ul>
            <Pagination
                offset={offset}
                limit={FINDING_OCCURRENCE_PAGE_SIZE}
                hasMore={
                    !history.error &&
                    history.data?.length === FINDING_OCCURRENCE_PAGE_SIZE &&
                    offset + FINDING_OCCURRENCE_PAGE_SIZE <= MAX_CAMPAIGN_RUN_OFFSET
                }
                onPageChange={setOffset}
            />
        </>
    );
}

// Opening bounded observation history never replays traffic or changes triage.
export function FindingOccurrences({ findingId, campaignId }: { findingId: string; campaignId: string }) {
    const [open, setOpen] = useState(false);
    return (
        <section
            aria-label="Finding run observations"
            className="border border-base-300 rounded-box p-4 space-y-3 min-w-0"
        >
            <button
                type="button"
                className="font-semibold text-sm"
                aria-expanded={open}
                onClick={() => setOpen((value) => !value)}
            >
                {open ? "Hide" : "Show"} runs where this finding was observed
            </button>
            {open && <ObservationHistory findingId={findingId} campaignId={campaignId} />}
        </section>
    );
}
