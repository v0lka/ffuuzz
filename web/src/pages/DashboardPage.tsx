import { Disc3, Rocket, AlertTriangle, FlaskConical, ArrowRight } from "lucide-react";
import { Link } from "react-router-dom";
import { useHealth, useDashboardSummary, useCampaigns, useFindings } from "@/hooks/queries";
import { StatsCard } from "@/components/StatsCard";
import { CampaignTable } from "@/components/CampaignTable";
import { LoadingSpinner } from "@/components/LoadingSpinner";
import { FindingsTable } from "@/components/FindingsTable";
import { DashboardVisualization } from "@/components/DashboardVisualization";
import { ActionError } from "@/components/ActionError";
import { TrafficWelcome } from "@/components/TrafficWelcome";
import { TrafficActivityLinks } from "@/components/TrafficActivity";
import { useTrafficActivity } from "@/hooks/trafficActivity";

export default function DashboardPage() {
    const health = useHealth();
    const summary = useDashboardSummary();
    const activeCampaigns = useCampaigns({ status: "RUNNING", limit: 10 });
    const recentFindings = useFindings({ limit: 10 });
    const traffic = useTrafficActivity();
    const ready = health.data?.status === "ok" && !health.error && !summary.error;
    const hasTraffic = ready && (summary.data?.recordings ?? 0) > 0;

    if (health.isLoading) return <LoadingSpinner />;

    return (
        <div className="min-w-0 w-full space-y-6">
            <header className="ff-page-header">
                <div className="min-w-0">
                    <p className="ff-page-eyebrow">WORKSPACE / HTTP</p>
                    <h1 className="text-2xl font-bold">Overview</h1>
                    <p className="ff-page-intro">
                        Review current activity, investigate findings or collect traffic for the next campaign.
                    </p>
                </div>
                <Link to="/recordings" className="btn btn-primary btn-sm">
                    Open traffic
                    <ArrowRight size={16} aria-hidden="true" />
                </Link>
            </header>
            <TrafficActivityLinks data={traffic.data} stale={traffic.isError} />
            {ready && summary.data?.recordings === 0 && traffic.isSuccess && !traffic.data?.length && (
                <TrafficWelcome />
            )}
            {hasTraffic && (
                <section className="ff-saved-traffic">
                    <p>
                        <strong>{summary.data!.recordings.toLocaleString()} saved recordings</strong>
                        <span className="block text-sm opacity-75">
                            Choose recordings to use as inputs for a campaign.
                        </span>
                    </p>
                    <Link to="/campaigns/new" className="btn btn-primary btn-sm">
                        Choose traffic for a campaign
                        <ArrowRight size={16} aria-hidden="true" />
                    </Link>
                </section>
            )}

            {/* Health failures remain distinct from the independently loaded dashboard data. */}
            {health.error && (
                <div className="space-y-2">
                    <ActionError error={health.error} action="Could not read service health" />
                    <button
                        type="button"
                        className="btn btn-outline btn-sm"
                        disabled={health.isFetching}
                        onClick={() => {
                            void health.refetch();
                        }}
                    >
                        Retry service health
                    </button>
                </div>
            )}

            {/* These aggregates retain their HTTP scope; native gRPC stays separate. */}
            <section aria-label="HTTP summary" className="space-y-3">
                <h2 className="text-sm font-semibold">HTTP totals</h2>
                <div className="grid grid-cols-2 lg:grid-cols-4 gap-3 [&_.stat]:min-w-0 [&_.stat]:p-4 [&_.stat-title]:whitespace-normal [&_.stat-value]:text-2xl [&_.stat-value]:whitespace-normal [&_.stat-value]:break-all">
                    <StatsCard icon={<Disc3 size={24} />} label="Recordings" value={summary.data?.recordings ?? "—"} />
                    <StatsCard
                        icon={<Rocket size={24} />}
                        label="Active Campaigns"
                        value={summary.data?.active_campaigns ?? "—"}
                    />
                    <StatsCard
                        icon={<FlaskConical size={24} />}
                        label="Total Campaigns"
                        value={summary.data?.campaigns ?? "—"}
                    />
                    <StatsCard
                        icon={<AlertTriangle size={24} />}
                        label="Total Findings"
                        value={summary.data?.findings ?? "—"}
                    />
                </div>

                {/* Precomputed totals expose their freshness independently of live run charts. */}
                {summary.data?.source === "materialized_view" && (
                    <p role="status" className="text-xs opacity-70">
                        Totals are a precomputed snapshot.{" "}
                        {summary.data.as_of && Number.isFinite(Date.parse(summary.data.as_of)) ? (
                            <>
                                Updated:{" "}
                                <time dateTime={summary.data.as_of}>
                                    {new Date(summary.data.as_of).toLocaleString()}
                                </time>
                                .
                            </>
                        ) : (
                            "Snapshot update time unavailable."
                        )}
                    </p>
                )}

                {/* Refresh errors retain cached totals and identify their stale state. */}
                {summary.error && (
                    <div className="space-y-2">
                        <ActionError
                            error={summary.error}
                            action={
                                summary.data
                                    ? "Could not refresh totals; showing the last available totals"
                                    : "Could not load totals"
                            }
                        />
                        <button
                            type="button"
                            className="btn btn-outline btn-sm"
                            disabled={summary.isFetching}
                            onClick={() => {
                                void summary.refetch();
                            }}
                        >
                            Retry totals
                        </button>
                    </div>
                )}
            </section>

            <div className="grid min-w-0 gap-5 2xl:grid-cols-2">
                <section aria-label="Active HTTP campaigns" className="ff-overview-panel">
                    <div className="ff-panel-heading">
                        <div>
                            <h2 className="text-lg font-semibold">Active Campaigns</h2>
                            <p className="text-xs opacity-70 mt-1">Up to 10 running HTTP campaigns.</p>
                        </div>
                        <Link to="/campaigns" className="link link-primary text-xs">
                            All campaigns
                        </Link>
                    </div>
                    {/* An unread list is not an empty list; cached rows remain visible on failure. */}
                    {activeCampaigns.isLoading && (
                        <p role="status" className="text-sm">
                            Loading active campaigns…
                        </p>
                    )}
                    {activeCampaigns.error && (
                        <div className="space-y-2">
                            <ActionError
                                error={activeCampaigns.error}
                                action={
                                    activeCampaigns.data
                                        ? "Could not refresh active campaigns; showing the last available active campaigns"
                                        : "Could not load active campaigns"
                                }
                            />
                            <button
                                type="button"
                                className="btn btn-outline btn-sm"
                                disabled={activeCampaigns.isFetching}
                                onClick={() => {
                                    void activeCampaigns.refetch();
                                }}
                            >
                                Retry active campaigns
                            </button>
                        </div>
                    )}
                    {activeCampaigns.data && activeCampaigns.data.length > 0 ? (
                        <CampaignTable campaigns={activeCampaigns.data} timeField="started_at" />
                    ) : !activeCampaigns.isLoading && !activeCampaigns.error && activeCampaigns.data ? (
                        <p className="text-sm opacity-60">No active campaigns</p>
                    ) : null}
                </section>

                <section aria-label="Recent HTTP findings" className="ff-overview-panel">
                    <div className="ff-panel-heading">
                        <div>
                            <h2 className="text-lg font-semibold">Recent Findings</h2>
                            <p className="text-xs opacity-70 mt-1">The latest 10 HTTP findings.</p>
                        </div>
                        <Link to="/findings" className="link link-primary text-xs">
                            All findings
                        </Link>
                    </div>
                    {recentFindings.isLoading && (
                        <p role="status" className="text-sm">
                            Loading recent findings…
                        </p>
                    )}
                    {recentFindings.error && (
                        <div className="space-y-2">
                            <ActionError
                                error={recentFindings.error}
                                action={
                                    recentFindings.data
                                        ? "Could not refresh recent findings; showing the last available recent findings"
                                        : "Could not load recent findings"
                                }
                            />
                            <button
                                type="button"
                                className="btn btn-outline btn-sm"
                                disabled={recentFindings.isFetching}
                                onClick={() => {
                                    void recentFindings.refetch();
                                }}
                            >
                                Retry recent findings
                            </button>
                        </div>
                    )}
                    {recentFindings.data && recentFindings.data.length > 0 ? (
                        <div className="min-w-0 w-full overflow-x-auto">
                            <FindingsTable findings={recentFindings.data} from="/" />
                        </div>
                    ) : !recentFindings.isLoading && !recentFindings.error && recentFindings.data ? (
                        <p className="text-sm opacity-60">No findings yet</p>
                    ) : null}
                </section>
            </div>

            <DashboardVisualization />
        </div>
    );
}
