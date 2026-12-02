import { ActionError } from "@/components/ActionError";
import { FindingsTable } from "@/components/FindingsTable";
import { FindingsTimeline } from "@/components/FindingsTimeline";
import { LoadingSpinner } from "@/components/LoadingSpinner";
import { Pagination } from "@/components/Pagination";
import type { Finding } from "@/types/api";
import { type CampaignWorkspaceTab } from "@/utils/campaignWorkspace";
import type { FindingFilterName, FindingListFilters } from "@/hooks/findingListState";
import { FINDING_MAX_OFFSET } from "@/hooks/findingListState";
import { findingTypeLabels } from "@/utils/formatting";
import { FindingReviewFilters } from "./FindingFilters";

export function CampaignFindingsPanel({
    tab,
    findingsView,
    campaignId,
    findings,
    findingOffset,
    onPageChange,
    pageSize,
    onViewChange,
    sseEnabled,
    isConnected,
    filters,
    onFilterChange,
    onClearFilters,
    hasFilters,
}: {
    tab: CampaignWorkspaceTab;
    findingsView: "table" | "timeline";
    campaignId: string;
    findings: {
        data: Finding[] | undefined;
        error: Error | null;
        loading: boolean;
        fetching: boolean;
        onRetry: () => void;
    };
    findingOffset: number;
    onPageChange: (offset: number) => void;
    pageSize: number;
    onViewChange: (view: "table" | "timeline") => void;
    sseEnabled: boolean;
    isConnected: boolean;
    filters: FindingListFilters;
    onFilterChange: (name: FindingFilterName, value: string) => void;
    onClearFilters: () => void;
    hasFilters: boolean;
}) {
    return (
        <section
            role="tabpanel"
            id="campaign-panel-findings"
            aria-labelledby="campaign-tab-findings"
            hidden={tab !== "findings"}
            className="min-w-0"
        >
            {tab === "findings" && (
                <div className="space-y-4">
                    <div className="ff-view-switch" role="group" aria-label="Finding views">
                        <button
                            type="button"
                            aria-pressed={findingsView === "table"}
                            onClick={() => onViewChange("table")}
                        >
                            Finding list
                        </button>
                        <button
                            type="button"
                            aria-pressed={findingsView === "timeline"}
                            onClick={() => onViewChange("timeline")}
                        >
                            Timeline
                        </button>
                    </div>
                    {findingsView === "timeline" ? (
                        <>
                            {hasFilters && (
                                <p className="text-xs opacity-70">
                                    Timeline includes all campaign findings. Your finding-list filters are retained.
                                </p>
                            )}
                            <FindingsTimeline
                                key={campaignId}
                                campaignId={campaignId}
                                live={sseEnabled}
                                connected={isConnected}
                            />
                        </>
                    ) : (
                        <div className="space-y-4">
                            <section aria-label="Campaign finding filters" className="ff-list-filters">
                                <label className="ff-list-filter">
                                    Type
                                    <select
                                        aria-label="Filter campaign findings by type"
                                        className="select select-bordered select-sm w-full mt-1"
                                        value={filters.type}
                                        onChange={(event) => onFilterChange("type", event.target.value)}
                                    >
                                        <option value="">All types</option>
                                        {Object.entries(findingTypeLabels).map(([value, label]) => (
                                            <option key={value} value={value}>
                                                {label}
                                            </option>
                                        ))}
                                    </select>
                                </label>
                                <label className="ff-list-filter">
                                    Status
                                    <select
                                        aria-label="Filter campaign findings by status"
                                        className="select select-bordered select-sm w-full mt-1"
                                        value={filters.status}
                                        onChange={(event) => onFilterChange("status", event.target.value)}
                                    >
                                        <option value="">All statuses</option>
                                        <option value="CONFIRMED">CONFIRMED</option>
                                        <option value="UNCONFIRMED">UNCONFIRMED</option>
                                    </select>
                                </label>
                                <FindingReviewFilters filters={filters} onChange={onFilterChange} />
                                {hasFilters && (
                                    <button type="button" className="btn btn-ghost btn-sm" onClick={onClearFilters}>
                                        Clear finding filters
                                    </button>
                                )}
                                <p className="basis-full text-xs opacity-70">
                                    Filters apply to all findings in this campaign before pagination.
                                </p>
                            </section>
                            {/* Empty results require a successful read; refresh errors retain the page. */}
                            {findings.error && (
                                <div className="space-y-2">
                                    <ActionError
                                        error={findings.error}
                                        action={
                                            findings.data
                                                ? "Could not refresh findings; showing the last available findings"
                                                : "Could not load findings"
                                        }
                                    />
                                    <button
                                        type="button"
                                        className="btn btn-outline btn-sm"
                                        disabled={findings.fetching}
                                        onClick={() => {
                                            void findings.onRetry();
                                        }}
                                    >
                                        Retry findings
                                    </button>
                                </div>
                            )}
                            {findings.loading ? (
                                <LoadingSpinner />
                            ) : findings.data && findings.data.length > 0 ? (
                                <>
                                    <FindingsTable findings={findings.data} />
                                </>
                            ) : !findings.error && findings.data ? (
                                <p className="text-sm opacity-60 p-4">
                                    {hasFilters
                                        ? "No matching findings on this page. Adjust the filters or return to the previous page."
                                        : findingOffset
                                          ? "No findings on this page. Return to the previous page."
                                          : "No findings yet"}
                                </p>
                            ) : null}
                            {(findingOffset > 0 || !!findings.data?.length) && (
                                <Pagination
                                    offset={findingOffset}
                                    limit={pageSize}
                                    maxOffset={FINDING_MAX_OFFSET}
                                    hasMore={!findings.loading && !findings.error && findings.data?.length === pageSize}
                                    onPageChange={onPageChange}
                                />
                            )}
                        </div>
                    )}
                </div>
            )}
        </section>
    );
}
