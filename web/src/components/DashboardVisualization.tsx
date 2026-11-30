import { useState } from "react";
import { Link } from "react-router-dom";
import { useCampaign, useCampaignChoices, useCampaignStats } from "@/hooks/queries";
import { useCampaignStream } from "@/hooks/useSSE";
import { CampaignVisualization } from "./CampaignVisualization";
import { FindingsTimeline } from "./FindingsTimeline";
import { ActionError } from "./ActionError";
import { ControlTrends } from "./ControlTrends";

function LiveRun({ id }: { id: string }) {
    const campaign = useCampaign(id);
    const live = ["STARTING", "RUNNING", "STOPPING"].includes(campaign.data?.status ?? "");
    const stream = useCampaignStream(id, live);
    const stats = useCampaignStats(id, !stream.isConnected, live && !stream.isConnected ? 5000 : false);
    return (
        <div className="space-y-5">
            <p className="text-xs opacity-70">
                {live
                    ? stream.isConnected
                        ? "Live via SSE"
                        : "Reconnecting · REST polling every 5 seconds"
                    : "Persisted campaign snapshot"}
            </p>
            <ActionError error={stream.error} action="Live stream unavailable; using REST polling" />
            <ActionError error={campaign.error} action="Could not refresh campaign" />
            <CampaignVisualization campaignId={id} live={live} connected={stream.isConnected} />
            <ActionError error={stats.error} action="Could not load control trends" />
            <ControlTrends trends={stats.data?.execution?.trends} />
            <FindingsTimeline campaignId={id} live={live} connected={stream.isConnected} />
        </div>
    );
}

// Selection is page-local; chart history comes entirely from the backend.
export function DashboardVisualization() {
    const choices = useCampaignChoices();
    const campaigns = choices.data?.pages.flat() ?? [];
    const [selected, setSelected] = useState("");
    const id =
        selected ||
        campaigns.find((campaign) => ["RUNNING", "STARTING"].includes(campaign.status))?.id ||
        campaigns[0]?.id;
    return (
        <section aria-label="Campaign dashboard" className="space-y-4 border border-base-300 rounded-box p-4">
            <div className="flex items-center justify-between gap-3 flex-wrap">
                <h2 className="text-lg font-semibold">Campaign dashboard</h2>
                <Link to="/campaigns/compare" className="btn btn-sm btn-outline">
                    Compare campaigns
                </Link>
            </div>
            <p className="text-sm opacity-70">Saved measurements and finding history for the selected HTTP campaign.</p>
            <ActionError error={choices.error} action="Could not load campaign choices" />
            {choices.error && (
                <button
                    className="btn btn-sm"
                    onClick={() => {
                        void choices.refetch();
                    }}
                >
                    Retry campaign choices
                </button>
            )}
            {choices.isLoading ? (
                <p role="status">Loading campaigns…</p>
            ) : !campaigns.length ? (
                <p className="text-sm opacity-70">Create a campaign to view run measurements.</p>
            ) : (
                <>
                    <label className="text-sm flex flex-wrap gap-2 items-center">
                        Visualize campaign
                        <select
                            aria-label="Visualize campaign"
                            className="select select-bordered max-w-full"
                            value={id}
                            onChange={(event) => setSelected(event.target.value)}
                        >
                            {campaigns.map((campaign) => (
                                <option key={campaign.id} value={campaign.id}>
                                    {campaign.name} · {campaign.status}
                                </option>
                            ))}
                        </select>
                    </label>
                    {id && (
                        <Link className="link link-primary text-sm" to={`/campaigns/${id}`}>
                            Open selected campaign
                        </Link>
                    )}
                    {choices.hasNextPage && (
                        <button
                            className="btn btn-sm"
                            disabled={choices.isFetchingNextPage}
                            onClick={() => {
                                void choices.fetchNextPage();
                            }}
                        >
                            Load more campaigns
                        </button>
                    )}
                    {id && <LiveRun key={id} id={id} />}
                </>
            )}
        </section>
    );
}
