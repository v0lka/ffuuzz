import { useRef } from "react";
import { useKeyboardShortcuts } from "@/hooks/useKeyboardShortcuts";
import { AlertTriangle } from "lucide-react";
import { useFindings, useCampaignChoices } from "@/hooks/queries";
import { ErrorAlert } from "@/components/ErrorAlert";
import { EmptyState } from "@/components/EmptyState";
import { FindingsTable } from "@/components/FindingsTable";
import { ReportExport } from "@/components/ReportExport";
import { PaginatedResults } from "@/components/PaginatedResults";
import { ApiClientError } from "@/api/client";
import { FINDING_MAX_OFFSET, useFindingListState } from "@/hooks/findingListState";
import { FindingReviewFilters } from "@/components/FindingFilters";

import { findingTypeLabels } from "@/utils/formatting";

const PAGE_SIZE = 20;

export default function FindingsPage() {
    const filter = useRef<HTMLSelectElement>(null);
    useKeyboardShortcuts({ f: () => filter.current?.focus() });
    const { filters, request, offset, setOffset, setFilter, clearFilters, hasFilters } = useFindingListState();
    const { campaign_id: campaignId, type: typeFilter, status: statusFilter } = filters;

    const campaigns = useCampaignChoices();
    const { data, isLoading, error } = useFindings({
        ...request,
        limit: PAGE_SIZE,
        offset,
    });

    // Build campaign name lookup
    const campaignNames = new Map<string, string>();
    campaigns.data?.pages.flat().forEach((c) => campaignNames.set(c.id, c.name));

    return (
        <div className="min-w-0 w-full space-y-6">
            <header className="ff-page-header">
                <div className="min-w-0">
                    <p className="ff-page-eyebrow">03 / DISCOVER · HTTP</p>
                    <h1 className="text-2xl font-bold">Findings</h1>
                    <p className="ff-page-intro">
                        Inspect HTTP anomalies, their confirmation status and saved LLM assessments. Filter by campaign,
                        type or status to focus the investigation.
                    </p>
                </div>
                <div className="ff-page-actions">
                    <ReportExport mode="findings" filter={request} />
                </div>
            </header>

            {/* Filters */}
            <section aria-label="Finding filters" className="ff-list-filters">
                <div className="min-w-0">
                    <h2 className="font-semibold text-sm">Filter findings</h2>
                    <p className="text-xs opacity-70 mt-1">Press f to focus the campaign filter.</p>
                </div>
                <label className="ff-list-filter ff-list-filter-wide">
                    Campaign
                    <select
                        ref={filter}
                        aria-label="Filter findings by campaign"
                        className="select select-bordered select-sm w-full mt-1"
                        value={campaignId}
                        onChange={(e) => {
                            setFilter("campaign_id", e.target.value);
                        }}
                    >
                        <option value="">All Campaigns</option>
                        {campaigns.data?.pages.flat().map((c) => (
                            <option key={c.id} value={c.id}>
                                {c.name}
                            </option>
                        ))}
                    </select>
                </label>
                <label className="ff-list-filter">
                    Type
                    <select
                        aria-label="Filter findings by type"
                        className="select select-bordered select-sm w-full mt-1"
                        value={typeFilter}
                        onChange={(e) => {
                            setFilter("type", e.target.value);
                        }}
                    >
                        <option value="">All Types</option>
                        {Object.keys(findingTypeLabels).map((type) => (
                            <option key={type} value={type}>
                                {type.replace(/_/g, " ")}
                            </option>
                        ))}
                    </select>
                </label>
                <label className="ff-list-filter">
                    Status
                    <select
                        aria-label="Filter findings by status"
                        className="select select-bordered select-sm w-full mt-1"
                        value={statusFilter}
                        onChange={(e) => {
                            setFilter("status", e.target.value);
                        }}
                    >
                        <option value="">All Statuses</option>
                        <option value="UNCONFIRMED">UNCONFIRMED</option>
                        <option value="CONFIRMED">CONFIRMED</option>
                    </select>
                </label>
                <FindingReviewFilters filters={filters} onChange={setFilter} />
                {hasFilters && (
                    <button type="button" className="btn btn-ghost btn-sm" onClick={clearFilters}>
                        Clear filters
                    </button>
                )}
                <p className="basis-full text-xs opacity-70">
                    Filters apply to the complete saved set before pagination. Human review is separate from detector
                    confirmation and severity.
                </p>
                {campaigns.hasNextPage && (
                    <button
                        className="btn btn-sm"
                        disabled={campaigns.isFetchingNextPage}
                        onClick={() => {
                            void campaigns.fetchNextPage();
                        }}
                    >
                        Load more campaigns
                    </button>
                )}
                {campaigns.error && (
                    <div className="basis-full min-w-0">
                        <ErrorAlert message="Could not load campaigns" />
                    </div>
                )}
            </section>

            {/* Empty and failed pages keep their route back to the previous result page. */}
            <section aria-label="Finding results" className="min-w-0 space-y-4">
                <div className="ff-panel-heading">
                    <h2 className="font-semibold text-lg">Saved findings</h2>
                    {!isLoading && !error && (
                        <span className="text-xs opacity-70">{data?.length ?? 0} on this page</span>
                    )}
                </div>
                <PaginatedResults
                    offset={offset}
                    limit={PAGE_SIZE}
                    maxOffset={FINDING_MAX_OFFSET}
                    count={data?.length ?? 0}
                    isLoading={isLoading}
                    onPageChange={setOffset}
                    error={
                        error ? (
                            <ErrorAlert
                                message={error instanceof ApiClientError ? error.message : "Failed to load findings"}
                            />
                        ) : undefined
                    }
                    empty={
                        <EmptyState
                            icon={<AlertTriangle size={48} />}
                            title={
                                hasFilters
                                    ? "No matching findings"
                                    : offset > 0
                                      ? "No findings on this page"
                                      : "No findings"
                            }
                            description={
                                hasFilters
                                    ? "No findings match these filters on this page. Adjust the filters or return to the previous page."
                                    : offset > 0
                                      ? "Return to the previous page to see earlier results."
                                      : "Findings will appear here when campaigns detect anomalies"
                            }
                        />
                    }
                >
                    <FindingsTable findings={data ?? []} showCampaign={true} campaignNames={campaignNames} />
                </PaginatedResults>
            </section>
        </div>
    );
}
