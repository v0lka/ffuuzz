import { useState } from "react";
import { Link, useLocation, useNavigate } from "react-router-dom";
import { useCampaignTimeline } from "@/hooks/visualization";
import { clampFindingOffset, FINDING_MAX_OFFSET, readFindingOffset } from "@/hooks/findingListState";
import { useSectionScroll } from "@/hooks/useSectionScroll";
import { ActionError } from "./ActionError";
import { Pagination } from "./Pagination";

// Each server page is metadata-only; payloads never become timeline labels.
export function FindingsTimeline({
    campaignId,
    connected = false,
    live = false,
}: {
    campaignId: string;
    connected?: boolean;
    live?: boolean;
}) {
    const location = useLocation();
    const navigate = useNavigate();
    const campaignPath = `/campaigns/${campaignId}`;
    const inCampaign = location.pathname === campaignPath;
    const [dashboardOffset, setDashboardOffset] = useState(0);
    const offset = inCampaign
        ? readFindingOffset(new URLSearchParams(location.search).get("timeline_offset"))
        : dashboardOffset;
    const setOffset = (value: number) => {
        const nextOffset = clampFindingOffset(value);
        if (!inCampaign) {
            setDashboardOffset(nextOffset);
            return;
        }
        const params = new URLSearchParams(location.search);
        if (nextOffset) params.set("timeline_offset", String(nextOffset));
        else params.delete("timeline_offset");
        const search = params.toString();
        navigate(
            { pathname: location.pathname, search: search ? `?${search}` : "", hash: "" },
            { state: location.state, preventScrollReset: true },
        );
    };
    const query = useCampaignTimeline(campaignId, offset, live && !connected ? 5000 : false);
    useSectionScroll({ prefix: "finding-event-", ready: inCampaign && !!query.data?.items.length, focus: true });
    const returnFor = (id: string) => {
        // The dashboard's selected campaign lives locally. Its findings return to that campaign's timeline.
        const params = new URLSearchParams({ tab: "findings", findings_view: "timeline" });
        if (offset) params.set("timeline_offset", String(offset));
        const source = inCampaign ? `${location.pathname}${location.search}` : `${campaignPath}?${params}`;
        return `${source}#finding-event-${id}`;
    };
    return (
        <section aria-label="Findings timeline" className="space-y-3">
            <div className="flex justify-between items-center">
                <h2 className="font-semibold text-lg">Findings timeline</h2>
                <button
                    className="btn btn-ghost btn-xs"
                    onClick={() => {
                        void query.refetch();
                    }}
                    disabled={query.isFetching}
                >
                    Refresh timeline
                </button>
            </div>
            <p className="text-xs opacity-70">
                Newest findings first, across all runs of this campaign. Endpoint and mutation labels come from
                persisted finding metadata.
            </p>
            {query.isLoading && <p role="status">Loading timeline…</p>}
            <ActionError error={query.error} action="Could not load findings timeline" />
            {query.error && (
                <button
                    className="btn btn-sm"
                    onClick={() => {
                        void query.refetch();
                    }}
                >
                    Retry timeline
                </button>
            )}
            {query.data && (
                <>
                    {!query.data.items.length ? (
                        <p className="text-sm opacity-70">No findings on this timeline page.</p>
                    ) : (
                        <ol aria-label="Finding events" className="border-l-2 border-base-300 ml-2 space-y-4 pl-4">
                            {query.data.items.map((item) => (
                                <li
                                    key={item.id}
                                    id={`finding-event-${item.id}`}
                                    tabIndex={-1}
                                    className="relative text-sm"
                                >
                                    <span
                                        aria-hidden="true"
                                        className="absolute -left-[1.45rem] top-1.5 h-2 w-2 rounded-full bg-warning"
                                    />
                                    <time dateTime={item.created_at} className="text-xs opacity-70">
                                        {new Date(item.created_at).toLocaleString()}
                                    </time>
                                    <p>
                                        <Link
                                            className="link link-primary"
                                            to={`/findings/${item.id}`}
                                            state={{ from: returnFor(item.id) }}
                                        >
                                            {item.type}
                                        </Link>{" "}
                                        · {item.status}
                                        {item.severity ? ` · ${item.severity}` : ""}
                                    </p>
                                    <p className="font-mono text-xs break-all">
                                        {item.method} {item.endpoint}
                                    </p>
                                    <p className="text-xs">Mutation: {item.mutation_type || "Unavailable"}</p>
                                </li>
                            ))}
                        </ol>
                    )}
                    <Pagination
                        offset={offset}
                        limit={50}
                        maxOffset={FINDING_MAX_OFFSET}
                        hasMore={query.data.items.length === 50}
                        onPageChange={setOffset}
                    />
                </>
            )}
        </section>
    );
}
