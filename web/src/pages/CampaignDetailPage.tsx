import { focusWorkspaceTab } from "@/utils/tabFocus";
import { ApiClientError } from "@/api/client";
import { ActionError } from "@/components/ActionError";
import { CampaignActivity } from "@/components/CampaignActivity";
import { CampaignAnalysisJobs } from "@/components/CampaignAnalysisJobs";
import { CampaignCommandStatus } from "@/components/CampaignCommandStatus";
import { CampaignFindingsPanel } from "@/components/CampaignFindingsPanel";
import { CampaignHeader } from "@/components/CampaignHeader";
import { CampaignMLStatus } from "@/components/CampaignMLStatus";
import { CampaignParametersPanel } from "@/components/CampaignParametersPanel";
import { CampaignStreamStatus } from "@/components/CampaignStreamStatus";
import { CampaignVisualization } from "@/components/CampaignVisualization";
import { ControlTrends } from "@/components/ControlTrends";
import { ErrorAlert } from "@/components/ErrorAlert";
import { LoadingSpinner } from "@/components/LoadingSpinner";
import { ReportExport } from "@/components/ReportExport";
import { useCampaignRunChanges } from "@/hooks/campaignRuns";
import { useMLCapabilities } from "@/hooks/mlCapabilities";
import {
    useCampaign,
    useCampaignConfig,
    useCampaignFindings,
    useCampaignStats,
    useStartCampaign,
    useStopCampaign,
} from "@/hooks/queries";
import { useRenameCampaign } from "@/hooks/useRenameCampaign";
import { useFindingListState } from "@/hooks/findingListState";
import { useCampaignStream } from "@/hooks/useSSE";
import type { CampaignStatus } from "@/types/api";
import { campaignWorkspace, campaignWorkspaceTabs, type CampaignWorkspaceTab } from "@/utils/campaignWorkspace";
import { hasEnabledML, mlPausedMessage } from "@/utils/mlPause";
import { ArrowLeft, Pencil, Play, Square } from "lucide-react";
import { lazy, Suspense, useEffect, useState } from "react";
import { Link, useLocation, useNavigate, useParams } from "react-router-dom";

// Run history loads only when selected or reached through a saved run link.
const CampaignRuns = lazy(() =>
    import("@/components/CampaignRuns").then((module) => ({ default: module.CampaignRuns })),
);

const PAGE_SIZE = 20;
// Load offline clustering only when its campaign tab is opened.
const CampaignResponseClusters = lazy(() =>
    import("@/components/CampaignResponseClusters").then((module) => ({ default: module.CampaignResponseClusters })),
);
// Human-trained advice loads only when its campaign tab is opened.
const CampaignMLTriage = lazy(() =>
    import("@/components/CampaignMLTriage").then((module) => ({ default: module.CampaignMLTriage })),
);
// Advisory report history loads only when its tab or a saved report URL is opened.
const CampaignLLMReports = lazy(() =>
    import("@/components/CampaignLLMReports").then((module) => ({ default: module.CampaignLLMReports })),
);

function isActive(status: CampaignStatus) {
    return status === "RUNNING" || status === "STARTING";
}

function canStart(status: CampaignStatus) {
    return ["CREATED", "STOPPED", "FINISHED", "FAILED"].includes(status);
}

export default function CampaignDetailPage() {
    const { id } = useParams<{ id: string }>();
    const navigate = useNavigate();
    const location = useLocation();
    const findingList = useFindingListState("finding_");
    const workspace = campaignWorkspace(location.search);
    const { tab, analysisView, findingsView } = workspace;
    const [reportsOpened, setReportsOpened] = useState(tab === "reports");
    useEffect(() => {
        if (tab === "reports") setReportsOpened(true);
    }, [tab]);
    const selectView = (nextTab: CampaignWorkspaceTab, view?: { key: string; value: string }) => {
        const next = new URLSearchParams(location.search);
        next.set("tab", nextTab);
        if (view) next.set(view.key, view.value);
        navigate(
            { pathname: location.pathname, search: `?${next}`, hash: location.hash },
            { state: location.state, preventScrollReset: true },
        );
    };

    const safeId = id ?? "";
    const campaign = useCampaign(safeId);
    const config = useCampaignConfig(safeId);
    const ml = useMLCapabilities(hasEnabledML(config.data?.ml));
    const startMutation = useStartCampaign(safeId);
    const stopMutation = useStopCampaign(safeId);
    const commandUnresolved = startMutation.isUnresolved || stopMutation.isUnresolved;
    const rename = useRenameCampaign(safeId);
    const [renaming, setRenaming] = useState(false);
    const [draftName, setDraftName] = useState("");

    useCampaignRunChanges(safeId, campaign.data?.status, campaign.data?.active_run_id);
    const findingOffset = findingList.offset;
    const campaignStatus = campaign.data?.status ?? "CREATED";
    const sseEnabled = isActive(campaignStatus) || campaignStatus === "STOPPING";

    const { isConnected, connectionState, retryAt, retry } = useCampaignStream(safeId, sseEnabled);

    const stats = useCampaignStats(safeId, !isConnected, isConnected ? false : 5_000);
    const findings = useCampaignFindings(
        safeId,
        {
            ...findingList.request,
            limit: PAGE_SIZE,
            offset: findingOffset,
        },
        isConnected ? false : 2_000,
    );

    if (!id) return <ErrorAlert message="Missing campaign ID" />;
    // A missing entity differs from a failed read; cached data survives transient errors.
    const notFound = campaign.error instanceof ApiClientError && campaign.error.status === 404;
    const c = notFound ? undefined : campaign.data;
    const noRecordings =
        c && (c.recording_ids !== undefined || c.recording_revision !== undefined) && !c.recording_ids?.length;
    const unavailable = campaign.isLoading ? (
        <LoadingSpinner />
    ) : (
        <div className="space-y-3">
            {notFound ? (
                <ErrorAlert
                    message="Campaign not found"
                    requestId={campaign.error instanceof ApiClientError ? campaign.error.requestId : undefined}
                />
            ) : campaign.error ? (
                <ActionError error={campaign.error} action="Could not load campaign" />
            ) : (
                <ErrorAlert message="Campaign details are unavailable" />
            )}
            <button
                type="button"
                className="btn btn-outline btn-sm"
                disabled={campaign.isFetching}
                onClick={() => {
                    void campaign.refetch();
                }}
            >
                Retry campaign
            </button>
        </div>
    );

    return (
        <div className="min-w-0 space-y-6">
            {c && (
                <>
                    <Link to="/campaigns" className="btn btn-ghost btn-sm gap-1">
                        <ArrowLeft size={16} />
                        Back
                    </Link>

                    {/* Failed refreshes retain the last observation and expose manual recovery. */}
                    {campaign.error && (
                        <div className="space-y-2">
                            <ActionError
                                error={campaign.error}
                                action="Could not refresh campaign; showing the last available campaign"
                            />
                            <button
                                type="button"
                                className="btn btn-outline btn-sm"
                                disabled={campaign.isFetching}
                                onClick={() => {
                                    void campaign.refetch();
                                }}
                            >
                                Retry campaign
                            </button>
                        </div>
                    )}
                </>
            )}

            {/* Keep the report form mounted while protected campaign data reloads. */}
            <CampaignHeader c={c} rename={rename} sseEnabled={sseEnabled} isConnected={isConnected}>
                <ReportExport key={safeId} mode="campaign" campaignId={safeId} available={!!c} />
                {c && (
                    <>
                        {canStart(c.status) && (
                            <button
                                className="btn btn-outline btn-sm"
                                disabled={rename.isPending || startMutation.isUnresolved || stopMutation.isUnresolved}
                                onClick={() => navigate(`/campaigns/${safeId}/edit`)}
                            >
                                <Pencil size={16} />
                                Edit
                            </button>
                        )}
                        {canStart(c.status) && (
                            <button
                                className="btn btn-outline btn-sm"
                                disabled={rename.isPending || startMutation.isUnresolved || stopMutation.isUnresolved}
                                onClick={() => {
                                    setDraftName(c.name);
                                    setRenaming(true);
                                    rename.reset();
                                }}
                            >
                                Rename
                            </button>
                        )}
                        {canStart(c.status) && (
                            <button
                                className="btn btn-success btn-sm"
                                disabled={
                                    noRecordings ||
                                    startMutation.isPending ||
                                    startMutation.isUnresolved ||
                                    stopMutation.isUnresolved ||
                                    rename.isPending
                                }
                                onClick={() => startMutation.mutate(safeId)}
                            >
                                <Play size={16} />
                                {startMutation.isPending ? "Starting…" : "Start"}
                            </button>
                        )}
                        {(isActive(c.status) || startMutation.isUnresolved || stopMutation.isUnresolved) && (
                            <button
                                className="btn btn-error btn-sm"
                                disabled={stopMutation.isPending || stopMutation.isUnresolved}
                                onClick={() => stopMutation.mutate(safeId)}
                            >
                                <Square size={16} />
                                {stopMutation.isPending ? "Stopping…" : "Stop"}
                            </button>
                        )}
                    </>
                )}
            </CampaignHeader>
            {c ? (
                <>
                    {/* Renaming sends one name-only edit; failed edits keep the draft available. */}
                    {renaming && canStart(c.status) && (
                        <form
                            className="ff-inline-editor flex flex-wrap items-end gap-2"
                            onSubmit={(event) => {
                                event.preventDefault();
                                const name = draftName.trim();
                                if (!commandUnresolved && name && new TextEncoder().encode(name).length <= 255)
                                    rename.mutate(name, { onSuccess: () => setRenaming(false) });
                            }}
                        >
                            <label className="text-sm min-w-0">
                                Campaign name
                                <input
                                    aria-label="Campaign name"
                                    className="input input-bordered block mt-1 max-w-full"
                                    value={draftName}
                                    onChange={(event) => setDraftName(event.target.value)}
                                    maxLength={255}
                                    required
                                    disabled={rename.isPending || commandUnresolved}
                                />
                            </label>
                            <button
                                className="btn btn-primary btn-sm"
                                disabled={
                                    rename.isPending ||
                                    commandUnresolved ||
                                    !draftName.trim() ||
                                    new TextEncoder().encode(draftName.trim()).length > 255
                                }
                            >
                                Save name
                            </button>
                            <button
                                type="button"
                                className="btn btn-ghost btn-sm"
                                disabled={rename.isPending}
                                onClick={() => {
                                    setRenaming(false);
                                    rename.reset();
                                }}
                            >
                                Cancel rename
                            </button>
                        </form>
                    )}
                    <ActionError error={rename.error} action="Could not rename campaign" />
                    <CampaignCommandStatus action="Start" command={startMutation} campaignId={safeId} />
                    {canStart(c.status) && noRecordings && (
                        <p className="text-sm">
                            Select at least one recording before starting.{" "}
                            <Link className="link" to={`/campaigns/${safeId}/edit#campaign-edit-recordings`}>
                                Choose recordings
                            </Link>
                        </p>
                    )}
                    <CampaignCommandStatus action="Stop" command={stopMutation} campaignId={safeId} />
                    {((hasEnabledML(config.data?.ml) && ml.data?.paused) ||
                        startMutation.receipt?.error_code === "ML_PAUSED" ||
                        (startMutation.error instanceof ApiClientError &&
                            startMutation.error.code === "ML_PAUSED")) && (
                        <section
                            aria-label="Paused campaign ML settings"
                            className="border border-warning rounded-box p-3 text-sm space-y-2"
                        >
                            <p>{mlPausedMessage}</p>
                            {canStart(c.status) && (
                                <Link className="link" to={`/campaigns/${safeId}/edit`}>
                                    Review and disable saved ML settings
                                </Link>
                            )}
                        </section>
                    )}
                    {sseEnabled && (
                        <CampaignStreamStatus
                            phase={connectionState ?? (isConnected ? "live" : "connecting")}
                            retryAt={retryAt}
                            onRetry={retry}
                        />
                    )}
                    {/* Startup preparation precedes target traffic and has no silent mutation fallback. */}
                    {config.data?.mutations.llm?.enabled &&
                        (c.status === "STARTING" ||
                            startMutation.isPending ||
                            startMutation.error ||
                            startMutation.receipt?.status === "FAILED") && (
                            <p role="status" className="text-sm rounded-box border border-base-300 p-3">
                                LLM mutation payloads must be prepared before any target traffic. An unavailable
                                provider, missing recorded JSON string fields or a rejected plan stops startup. Check
                                the server's LLM settings and selected recordings before retrying Start.
                            </p>
                        )}

                    {/* Campaign totals and current-run timing have different scopes. */}
                    <CampaignActivity
                        sseEnabled={sseEnabled}
                        campaign={c}
                        stateError={campaign.error}
                        showFindingsAction={canStart(c.status) && c.status !== "CREATED" && tab !== "findings"}
                        onOpenFindings={() => selectView("findings")}
                        statistics={{
                            data: stats.data,
                            loading: stats.isLoading,
                            fetching: stats.isFetching,
                            error: stats.error,
                            onRetry: () => {
                                void stats.refetch();
                            },
                        }}
                        campaignId={safeId}
                    />

                    <div
                        role="tablist"
                        aria-label="Campaign workspace"
                        className="ff-workspace-tabs"
                        onKeyDown={focusWorkspaceTab}
                    >
                        {campaignWorkspaceTabs.map((item) => (
                            <button
                                key={item.id}
                                type="button"
                                role="tab"
                                id={`campaign-tab-${item.id}`}
                                aria-controls={`campaign-panel-${item.id}`}
                                aria-selected={tab === item.id}
                                tabIndex={tab === item.id ? 0 : -1}
                                className={`ff-workspace-tab${tab === item.id ? " is-active" : ""}`}
                                onClick={() => selectView(item.id)}
                            >
                                {item.label}
                                {item.id === "findings" ? ` (${c.progress?.findings_total ?? 0})` : ""}
                            </button>
                        ))}
                    </div>

                    <section
                        role="tabpanel"
                        id="campaign-panel-execution"
                        aria-labelledby="campaign-tab-execution"
                        hidden={tab !== "execution"}
                        className="min-w-0"
                    >
                        {tab === "execution" && (
                            <div className="space-y-5">
                                <ControlTrends trends={stats.data?.execution?.trends} />
                                <CampaignMLStatus stats={stats.data?.execution?.ml} />
                                <CampaignVisualization
                                    key={safeId}
                                    campaignId={safeId}
                                    live={sseEnabled}
                                    connected={isConnected}
                                />
                            </div>
                        )}
                    </section>
                    <section
                        role="tabpanel"
                        id="campaign-panel-runs"
                        aria-labelledby="campaign-tab-runs"
                        hidden={tab !== "runs"}
                        className="min-w-0"
                    >
                        {tab === "runs" && (
                            <Suspense fallback={<LoadingSpinner />}>
                                <CampaignRuns
                                    key={safeId}
                                    campaignId={safeId}
                                    status={c.status}
                                    activeRunId={c.active_run_id}
                                />
                            </Suspense>
                        )}
                    </section>

                    {/* Keep the existing analysis owner mounted: its exact submission and retry keys survive navigation. */}
                    <section
                        role="tabpanel"
                        id="campaign-panel-analysis"
                        aria-labelledby="campaign-tab-analysis"
                        hidden={tab !== "analysis"}
                        className="space-y-4 min-w-0"
                    >
                        {(workspace.triage || workspace.clusters) && (
                            <div className="ff-view-switch" role="group" aria-label="Analysis views">
                                <button
                                    type="button"
                                    aria-pressed={analysisView === "jobs"}
                                    onClick={() => selectView("analysis", { key: "analysis_view", value: "jobs" })}
                                >
                                    Batch jobs
                                </button>
                                {workspace.triage && (
                                    <button
                                        type="button"
                                        aria-pressed={analysisView === "mltriage"}
                                        onClick={() =>
                                            selectView("analysis", { key: "analysis_view", value: "mltriage" })
                                        }
                                    >
                                        Saved ML triage
                                    </button>
                                )}
                                {workspace.clusters && (
                                    <button
                                        type="button"
                                        aria-pressed={analysisView === "clusters"}
                                        onClick={() =>
                                            selectView("analysis", { key: "analysis_view", value: "clusters" })
                                        }
                                    >
                                        Saved response clusters
                                    </button>
                                )}
                            </div>
                        )}
                        <div hidden={analysisView !== "jobs"}>
                            <CampaignAnalysisJobs key={safeId} campaignId={safeId} />
                        </div>
                        {tab === "analysis" && analysisView === "mltriage" && (
                            <Suspense fallback={<LoadingSpinner />}>
                                <CampaignMLTriage key={safeId} campaignId={safeId} />
                            </Suspense>
                        )}
                        {tab === "analysis" && analysisView === "clusters" && (
                            <Suspense fallback={<LoadingSpinner />}>
                                <CampaignResponseClusters key={safeId} campaignId={safeId} />
                            </Suspense>
                        )}
                    </section>

                    {/* Mount advisory forms on first visit, then preserve drafts and unknown outcomes across tabs. */}
                    <section
                        role="tabpanel"
                        id="campaign-panel-reports"
                        aria-labelledby="campaign-tab-reports"
                        hidden={tab !== "reports"}
                        className="min-w-0"
                    >
                        {(reportsOpened || tab === "reports") && (
                            <Suspense fallback={<LoadingSpinner />}>
                                <CampaignLLMReports key={safeId} campaignId={safeId} visible={tab === "reports"} />
                            </Suspense>
                        )}
                    </section>

                    <CampaignFindingsPanel
                        tab={tab}
                        findingsView={findingsView}
                        campaignId={safeId}
                        findings={{
                            data: findings.data,
                            error: findings.error,
                            loading: findings.isLoading,
                            fetching: findings.isFetching,
                            onRetry: () => {
                                void findings.refetch();
                            },
                        }}
                        findingOffset={findingOffset}
                        onPageChange={findingList.setOffset}
                        filters={findingList.filters}
                        onFilterChange={findingList.setFilter}
                        onClearFilters={findingList.clearFilters}
                        hasFilters={findingList.hasFilters}
                        pageSize={PAGE_SIZE}
                        onViewChange={(view) => selectView("findings", { key: "findings_view", value: view })}
                        sseEnabled={sseEnabled}
                        isConnected={isConnected}
                    />

                    <CampaignParametersPanel tab={tab} c={c} config={config} />
                </>
            ) : (
                unavailable
            )}
        </div>
    );
}
