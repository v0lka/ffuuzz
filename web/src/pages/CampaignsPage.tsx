import { useState } from "react";
import { Link } from "react-router-dom";
import { useIsMutating, useQueryClient } from "@tanstack/react-query";
import { Plus, RefreshCw, Rocket } from "lucide-react";
import { campaignRenameKey } from "@/hooks/useRenameCampaign";
import { useCampaigns } from "@/hooks/queries";
import { ErrorAlert } from "@/components/ErrorAlert";
import { EmptyState } from "@/components/EmptyState";
import { CampaignTable } from "@/components/CampaignTable";
import { PaginatedResults } from "@/components/PaginatedResults";
import { ApiClientError } from "@/api/client";
import type { CampaignStatus } from "@/types/api";

const PAGE_SIZE = 20;
const statusOptions: Array<CampaignStatus | ""> = [
    "",
    "CREATED",
    "STARTING",
    "RUNNING",
    "STOPPING",
    "STOPPED",
    "FINISHED",
    "FAILED",
];

export default function CampaignsPage() {
    const [offset, setOffset] = useState(0);
    const [status, setStatus] = useState<string>("");
    const client = useQueryClient();
    const renaming = useIsMutating({ mutationKey: campaignRenameKey }) > 0;

    const { data, isLoading, isFetching, error, refetch, lastSuccessfulReadAt } = useCampaigns({
        status: status || undefined,
        limit: PAGE_SIZE,
        offset,
    });

    return (
        <div className="min-w-0 w-full space-y-6">
            <header className="ff-page-header">
                <div className="min-w-0">
                    <p className="ff-page-eyebrow">02 / TEST · HTTP</p>
                    <h1 className="text-2xl font-bold">Campaigns</h1>
                    <p className="ff-page-intro">
                        Saved HTTP campaigns, their status and cumulative test and finding counts. Open a campaign to
                        inspect its runs and results.
                    </p>
                </div>
                <div className="ff-page-actions">
                    <button
                        type="button"
                        className="btn btn-outline btn-sm"
                        disabled={isFetching || renaming}
                        onClick={() => {
                            if (!client.isMutating({ mutationKey: campaignRenameKey }))
                                void refetch({ cancelRefetch: false });
                        }}
                    >
                        <RefreshCw size={16} aria-hidden="true" />
                        {isFetching ? "Refreshing…" : "Refresh"}
                    </button>
                    <Link to="/campaigns/compare" className="btn btn-outline btn-sm">
                        Compare campaigns
                    </Link>
                    <Link to="/campaigns/new" className="btn btn-primary btn-sm">
                        <Plus size={16} />
                        New Campaign
                    </Link>
                </div>
            </header>
            <p className="text-xs opacity-70" role="status">
                {lastSuccessfulReadAt !== null ? (
                    <>
                        Last successful read:{" "}
                        <time dateTime={new Date(lastSuccessfulReadAt).toISOString()}>
                            {new Date(lastSuccessfulReadAt).toLocaleString()}
                        </time>
                    </>
                ) : (
                    "The list has not been read successfully yet."
                )}
                {renaming && " Refresh is available after the campaign name has been saved."}
            </p>

            {/* Filter */}
            <section aria-label="Campaign filters" className="ff-list-filters">
                <div className="min-w-0">
                    <h2 className="font-semibold text-sm">Filter campaigns</h2>
                    <p className="text-xs opacity-70 mt-1">Choose a status to narrow this list.</p>
                </div>
                <label className="ff-list-filter">
                    Status
                    <select
                        aria-label="Filter campaigns by status"
                        className="select select-bordered select-sm w-full mt-1"
                        value={status}
                        onChange={(e) => {
                            setStatus(e.target.value);
                            setOffset(0);
                        }}
                    >
                        <option value="">All Statuses</option>
                        {statusOptions
                            .filter((s) => s !== "")
                            .map((s) => (
                                <option key={s} value={s}>
                                    {s}
                                </option>
                            ))}
                    </select>
                </label>
            </section>

            {/* Keep local filters mounted while result pages load or fail. */}
            <section aria-label="Campaign results" className="min-w-0 space-y-4">
                <div className="ff-panel-heading">
                    <h2 className="font-semibold text-lg">Saved campaigns</h2>
                    {!isLoading && !error && (
                        <span className="text-xs opacity-70">{data?.length ?? 0} on this page</span>
                    )}
                </div>
                <PaginatedResults
                    offset={offset}
                    limit={PAGE_SIZE}
                    count={data?.length ?? 0}
                    isLoading={isLoading}
                    onPageChange={setOffset}
                    error={
                        error ? (
                            <ErrorAlert
                                message={error instanceof ApiClientError ? error.message : "Failed to load campaigns"}
                            />
                        ) : undefined
                    }
                    empty={
                        <EmptyState
                            icon={<Rocket size={48} />}
                            title={
                                status
                                    ? "No matching campaigns"
                                    : offset > 0
                                      ? "No campaigns on this page"
                                      : "No campaigns yet"
                            }
                            description={
                                status
                                    ? "No campaigns with this status on this page. Change the filter or return to the previous page."
                                    : offset > 0
                                      ? "Return to the previous page to see earlier results."
                                      : "Create a campaign to start fuzzing"
                            }
                            action={
                                <Link to="/campaigns/new" className="btn btn-primary btn-sm">
                                    <Plus size={16} />
                                    New Campaign
                                </Link>
                            }
                        />
                    }
                >
                    <CampaignTable campaigns={data ?? []} />
                </PaginatedResults>
            </section>
        </div>
    );
}
