import { ActionError } from "@/components/ActionError";
import { AutopilotFrog } from "@/components/AutopilotFrog";
import { WorkProgress, type WorkPhase } from "@/components/WorkProgress";
import { totalFindings } from "@/hooks/useSSE";
import type { Campaign, CampaignStats } from "@/types/api";
import { Link } from "react-router-dom";

const campaignPresentation: Record<Campaign["status"], { label: string; phase: WorkPhase }> = {
    CREATED: { label: "Ready to start", phase: "waiting" },
    STARTING: { label: "Preparing campaign", phase: "transition" },
    RUNNING: { label: "Running checks", phase: "active" },
    STOPPING: { label: "Stopping checks", phase: "active" },
    STOPPED: { label: "Campaign stopped", phase: "finished" },
    FINISHED: { label: "Campaign complete", phase: "finished" },
    FAILED: { label: "Campaign failed", phase: "error" },
};

export function CampaignActivity({
    sseEnabled,
    campaign,
    stateError,
    showFindingsAction,
    onOpenFindings,
    statistics,
    campaignId,
}: {
    sseEnabled: boolean;
    campaign: Campaign;
    stateError: Error | null;
    showFindingsAction: boolean;
    onOpenFindings: () => void;
    statistics: {
        data: CampaignStats | undefined;
        loading: boolean;
        fetching: boolean;
        error: Error | null;
        onRetry: () => void;
    };
    campaignId: string;
}) {
    const compact = !sseEnabled;
    const presentation = stateError
        ? { label: "Campaign state could not be refreshed", phase: "unknown" as const }
        : campaignPresentation[campaign.status];
    return (
        <section
            aria-label="Campaign activity"
            className={`ff-process-card rounded-box border border-base-300 bg-base-200 ${compact ? "grid gap-x-6 gap-y-2 p-3 sm:grid-cols-[minmax(0,1fr)_auto]" : "p-4 space-y-3"}${sseEnabled && !stateError ? " is-working" : ""}`}
        >
            <div className="flex items-center gap-3 flex-wrap">
                {campaign.status === "RUNNING" && !stateError && (
                    <AutopilotFrog state="working" className="ff-campaign-lemur" />
                )}
                <div className="flex-1 min-w-0">
                    <WorkProgress
                        label={presentation.label}
                        phase={presentation.phase}
                        since={campaign.started_at}
                        until={campaign.finished_at}
                        timingLabel="Latest run elapsed"
                        updatedAt={campaign.updated_at}
                        asOf={stateError || (!sseEnabled && !campaign.finished_at) ? campaign.updated_at : undefined}
                    />
                </div>
                {showFindingsAction && (
                    <button type="button" className="btn btn-outline btn-sm" onClick={onOpenFindings}>
                        Open findings
                    </button>
                )}
            </div>
            {(statistics.data || campaign.progress) && (
                <dl className={compact ? "flex flex-wrap self-center gap-x-6 gap-y-2 text-sm" : "ff-process-metrics"}>
                    <div>
                        <dt className={compact ? "text-xs opacity-75" : undefined}>Campaign checks across all runs</dt>
                        <dd className={`${compact ? "text-xl" : "text-2xl"} font-bold tabular-nums`}>
                            {(statistics.data?.tests_total ?? campaign.progress?.tests_done ?? 0).toLocaleString()}
                        </dd>
                    </div>
                    <div>
                        <dt className={compact ? "text-xs opacity-75" : undefined}>Campaign findings</dt>
                        <dd className={`${compact ? "text-xl" : "text-2xl"} font-bold tabular-nums`}>
                            {(statistics.data
                                ? totalFindings(statistics.data)
                                : (campaign.progress?.findings_total ?? 0)
                            ).toLocaleString()}
                        </dd>
                    </div>
                </dl>
            )}
            {statistics.loading && (
                <p role="status" className="text-sm sm:col-span-2">
                    Loading campaign statistics…
                </p>
            )}
            {statistics.error && (
                <div className="space-y-2 sm:col-span-2">
                    <ActionError
                        error={statistics.error}
                        action={
                            statistics.data
                                ? "Could not refresh statistics; showing the last available statistics"
                                : "Could not load statistics"
                        }
                    />
                    <button
                        type="button"
                        className="btn btn-outline btn-sm"
                        disabled={statistics.fetching}
                        onClick={() => {
                            void statistics.onRetry();
                        }}
                    >
                        Retry statistics
                    </button>
                </div>
            )}
            <details className="ff-finding-details text-sm sm:col-span-2">
                <summary>Statistics details</summary>
                <p className="pb-2 opacity-75">
                    Finding counts cover the whole campaign. Manual reproduction measurements appear on each finding.
                    {campaign.active_run_id && (
                        <>
                            {" "}
                            <Link
                                className="link"
                                to={`/campaigns/${campaignId}?campaign_run=${encodeURIComponent(campaign.active_run_id)}`}
                            >
                                View latest main run
                            </Link>
                        </>
                    )}
                </p>
                {statistics.data && (
                    <dl className="flex flex-wrap gap-4 pb-2">
                        <div>
                            <dt>Latest run tests/sec</dt>
                            <dd>{statistics.data.tests_per_sec.toFixed(1)}</dd>
                        </div>
                        <div>
                            <dt>Timeouts</dt>
                            <dd>{statistics.data.timeouts}</dd>
                        </div>
                        <div>
                            <dt>5xx errors</dt>
                            <dd>{statistics.data.server_errors}</dd>
                        </div>
                        <div>
                            <dt>Latency regressions</dt>
                            <dd>{statistics.data.latency_regressions}</dd>
                        </div>
                        <div>
                            <dt>Regex matches</dt>
                            <dd>{statistics.data.regex_matches}</dd>
                        </div>
                    </dl>
                )}
            </details>
        </section>
    );
}
