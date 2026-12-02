import { focusWorkspaceTab } from "@/utils/tabFocus";
import { FindingOccurrences } from "@/components/FindingOccurrences";
import { ReproductionResult } from "@/components/ReproductionResult";
import { useParams, Link, useLocation, useNavigate } from "react-router-dom";
import { useEffect, useRef, useState } from "react";
import { UnsavedChangesWarning } from "@/components/UnsavedChangesWarning";
import { ArrowLeft, RefreshCw } from "lucide-react";
import { useFinding, useFindingArtifact, useReproduceFinding } from "@/hooks/queries";
import { LoadingSpinner } from "@/components/LoadingSpinner";
import { ErrorAlert } from "@/components/ErrorAlert";
import { FindingTypeBadge, FindingStatusBadge } from "@/components/StatusBadge";
import { ExchangeViewer } from "@/components/ExchangeViewer";
import { JsonViewer } from "@/components/JsonViewer";
import { formatDateTime } from "@/components/TimeAgo";
import { ActionError } from "@/components/ActionError";
import { FindingEvidenceViewer } from "@/components/FindingEvidenceViewer";
import { CURLExportButton } from "@/components/CURLExportButton";
import { FindingDiffViewer } from "@/components/FindingDiffViewer";
import { FindingReview } from "@/components/FindingReview";
import { FindingFeatures } from "@/components/FindingFeatures";
import { FindingAnalyses } from "@/components/FindingAnalyses";
import { MLFindingEvidence } from "@/components/MLFindingEvidence";
import { useMLCapabilities } from "@/hooks/mlCapabilities";
import { canReproduceFinding, isMLFinding, mlReproduction } from "@/utils/ml";
import type { Finding } from "@/types/api";
import { findingWorkspace, findingWorkspaceTabs, type FindingWorkspaceTab } from "@/utils/findingWorkspace";
import { FindingReviewSummary } from "@/components/FindingReviewSummary";

const observationTitles: Record<Finding["type"], string> = {
    TIMEOUT: "Request timed out",
    SERVER_ERROR: "Server returned an error",
    LATENCY_REGRESSION: "Response took longer",
    REGEX_MATCH: "Response matched a pattern",
    STATUS_CODE_CHANGE: "HTTP status changed",
    RESPONSE_SIZE_CHANGE: "Response size changed",
    HEADER_CHANGE: "Response headers changed",
    RESPONSE_DIFF: "Response content changed",
    CONNECTION_ERROR: "Connection failed",
    OPEN_REDIRECT: "Response redirected to another destination",
    REFLECTION: "Request input appeared in the response",
    ISOLATION_FOREST_ANOMALY: "Unusual response detected",
    EMBEDDING_ANOMALY: "Response meaning differed from baseline",
};

// The artifact reader exists only in Evidence, so leaving the panel cancels its read.
function FindingArtifactPreview({ finding }: { finding: Finding }) {
    const artifact = useFindingArtifact(finding.id);
    return (
        <div className="space-y-5 min-w-0">
            {artifact.data && <FindingDiffViewer finding={finding} artifact={artifact.data} />}
            <section aria-labelledby="artifact" className="min-w-0">
                <h3 id="artifact" className="font-semibold mb-3">
                    Artifact preview
                </h3>
                <p className="text-xs opacity-70 mb-2">
                    Recorded request/response data. Live control measurements and capture limitations appear in Finding
                    evidence.
                </p>
                {artifact.isLoading ? (
                    <LoadingSpinner />
                ) : artifact.error ? (
                    <ActionError error={artifact.error} action="Could not load artifact preview" />
                ) : artifact.data?.session?.entries ? (
                    <ExchangeViewer entries={artifact.data.session.entries} />
                ) : (
                    <p className="text-sm opacity-60">Artifact not available</p>
                )}
            </section>
        </div>
    );
}

export default function FindingDetailPage() {
    const { id } = useParams<{ id: string }>();
    const location = useLocation();
    const navigate = useNavigate();
    const tab = findingWorkspace(location.search, location.hash);
    const tabLocation = (nextTab: FindingWorkspaceTab, hash = location.hash) => {
        const next = new URLSearchParams(location.search);
        next.set("tab", nextTab);
        return { pathname: location.pathname, search: `?${next}`, hash };
    };
    const selectTab = (nextTab: FindingWorkspaceTab) =>
        navigate(tabLocation(nextTab), { state: location.state, preventScrollReset: true });

    const [reviewDirty, setReviewDirty] = useState(false);
    const safeId = id ?? "";
    const backTo = (location.state as { from?: string } | null)?.from ?? "/findings";
    const finding = useFinding(safeId);
    const ml = useMLCapabilities(!!finding.data && isMLFinding(finding.data.type));
    const { data, isLoading, error } = finding;
    const reproduceMutation = useReproduceFinding();
    const scrolled = useRef("");
    useEffect(() => {
        const anchor = location.hash === "#artifact" ? "artifact" : location.hash === "#review" ? "review" : "";
        const key = `${safeId}:${location.key}:${anchor}`;
        if (anchor && data && tab === (anchor === "review" ? "assessment" : "evidence") && scrolled.current !== key) {
            const target = document.getElementById(anchor);
            if (target) {
                target.scrollIntoView?.({ block: "start" });
                scrolled.current = key;
            }
        }
    }, [safeId, location.hash, location.key, tab, data]);

    if (!id) return <ErrorAlert message="Missing finding ID" />;
    if (isLoading) return <LoadingSpinner />;
    if (!data)
        return error ? (
            <ActionError error={error} action="Could not load finding" />
        ) : (
            <ErrorAlert message="Finding not found" />
        );

    const f = data;
    const mlFinding = isMLFinding(f.type);
    const canReproduce = canReproduceFinding(f.type, ml.data);
    const isReproducing = f.reproduce_status === "ENQUEUED" || f.reproduce_status === "RUNNING";
    const reproductionLabels: Record<string, string> = {
        ENQUEUED: "Waiting to reproduce",
        RUNNING: "Reproducing",
        INCONCLUSIVE: "Inconclusive",
        CONFIRMED: mlFinding ? "Observation reproduced (CONFIRMED)" : "Reproduced",
        NOT_REPRODUCED: "Not reproduced",
        FAILED: "Reproduction failed",
    };

    return (
        <div className="space-y-6 min-w-0">
            <UnsavedChangesWarning
                when={reviewDirty}
                includeSearchChanges={false}
                message="Leaving will close the unsaved draft. A save request that has already been sent will not be canceled. Check the result in the review history."
                confirmLabel="Leave page"
            />
            <ActionError error={error} action="Could not refresh finding" />
            <Link to={backTo} className="btn btn-ghost btn-sm gap-1">
                <ArrowLeft size={16} />
                Back
            </Link>

            <header className="ff-page-header">
                <div className="min-w-0 space-y-2">
                    <p className="ff-page-eyebrow">03 / FINDING · HTTP</p>
                    <h1 className="text-2xl font-bold">{observationTitles[f.type] ?? "Finding"}</h1>
                    <p className="font-mono text-sm break-words">
                        {f.method} {f.endpoint}
                    </p>
                </div>
            </header>

            {/* Keep the detector, reproduction and human decision visibly independent. */}
            <div className="ff-finding-summary">
                <section className="ff-summary-panel space-y-2">
                    <h2 className="font-semibold">Detector observation</h2>
                    <FindingTypeBadge type={f.type} />
                    <div className="flex items-center gap-2 flex-wrap">
                        Formal status <FindingStatusBadge status={f.status} />
                    </div>
                    <p className="text-xs opacity-75">
                        {f.status === "CONFIRMED"
                            ? "The detector observation was reproduced. This is not a vulnerability verdict."
                            : "The detector observation has not been confirmed."}
                    </p>
                    {f.type === "TIMEOUT" && <p>Timeout threshold: {f.details.timeout_ms}ms</p>}
                    {f.type === "LATENCY_REGRESSION" && (
                        <p>
                            {f.details.observed_ms}ms observed · {f.details.baseline_ms}ms baseline
                        </p>
                    )}
                    {f.type === "SERVER_ERROR" && <p>HTTP Status: {f.details.http_status}</p>}
                    {f.severity && <p>Formal severity: {f.severity}</p>}
                </section>
                <section className="ff-summary-panel space-y-2">
                    <h2 className="font-semibold">Reproduction</h2>
                    <p className="text-xs opacity-75">Separate manual repeat of the saved case.</p>
                    <p aria-label="Reproduction status">
                        {!f.reproduce_status
                            ? "Not run yet"
                            : (reproductionLabels[f.reproduce_status] ?? f.reproduce_status)}
                    </p>
                    {!isReproducing && f.reproduce_result && (
                        <p className="text-sm opacity-75">
                            {f.reproduce_result.completed_runs} of {f.reproduce_result.runs} comparisons completed
                        </p>
                    )}
                    <div className="ff-page-actions">
                        {canReproduce && (
                            <button
                                type="button"
                                className="btn btn-primary btn-sm"
                                disabled={isReproducing || reproduceMutation.isPending}
                                onClick={() => reproduceMutation.mutate({ id: safeId, runs: 3 })}
                            >
                                <RefreshCw size={16} aria-hidden="true" />
                                Reproduce (3 runs)
                            </button>
                        )}
                        {f.reproduce_status && (
                            <button
                                type="button"
                                className="btn btn-ghost btn-sm"
                                disabled={finding.isFetching}
                                onClick={() => {
                                    void finding.refetch();
                                }}
                            >
                                Refresh reproduction status
                            </button>
                        )}
                    </div>
                </section>
                <section className="ff-summary-panel space-y-2">
                    <h2 className="font-semibold">Human review</h2>
                    <FindingReviewSummary review={f.human_review} />
                    <p className="text-xs opacity-75">Record your assessment and its rationale.</p>
                    <Link
                        className="btn btn-outline btn-sm"
                        to={tabLocation("assessment", "#review")}
                        state={location.state}
                        preventScrollReset
                    >
                        Go to human review
                    </Link>
                </section>
            </div>
            {mlFinding && (
                <p className="text-sm opacity-75">
                    {!canReproduce && "This detector is unavailable for new reproduction. "} {mlReproduction}
                </p>
            )}
            {finding.reproductionPollingExpired && isReproducing && (
                <p role="status" className="text-sm text-warning">
                    Automatic reproduction updates paused after 2 minutes. The server may still be working. Use Refresh
                    reproduction status to check again.
                </p>
            )}
            <ActionError error={reproduceMutation.error} action="Reproduction failed" />

            <details className="ff-finding-details text-sm">
                <summary>Technical details</summary>
                <div className="space-y-2 pb-2">
                    <p className="break-all">
                        Finding ID: <code>{f.id}</code>
                    </p>
                    {f.owasp_category && <p>OWASP: {f.owasp_category}</p>}
                    {f.reproducibility !== undefined && <p>Reproducibility: {(f.reproducibility * 100).toFixed(0)}%</p>}
                    {f.group_id && <p className="break-all">Group: {f.group_id}</p>}
                    {!mlFinding &&
                        !["TIMEOUT", "LATENCY_REGRESSION", "SERVER_ERROR", "REGEX_MATCH"].includes(f.type) && (
                            <JsonViewer data={f.details} />
                        )}
                </div>
            </details>

            <div
                role="tablist"
                aria-label="Finding workspace"
                className="ff-workspace-tabs"
                onKeyDown={focusWorkspaceTab}
            >
                {findingWorkspaceTabs.map((item) => (
                    <button
                        key={item.id}
                        type="button"
                        role="tab"
                        id={`finding-tab-${item.id}`}
                        aria-controls={`finding-panel-${item.id}`}
                        aria-selected={tab === item.id}
                        tabIndex={tab === item.id ? 0 : -1}
                        className={`ff-workspace-tab${tab === item.id ? " is-active" : ""}`}
                        onClick={() => selectTab(item.id)}
                    >
                        {item.label}
                    </button>
                ))}
            </div>

            <section
                role="tabpanel"
                id="finding-panel-evidence"
                aria-labelledby="finding-tab-evidence"
                hidden={tab !== "evidence"}
                className="min-w-0"
            >
                {tab === "evidence" && (
                    <div className="space-y-5">
                        {mlFinding && <MLFindingEvidence receipt={f.details.ml} type={f.type} />}
                        <FindingEvidenceViewer key={safeId} findingId={safeId} finding={f} />
                        {f.artifact_id && <FindingArtifactPreview key={safeId} finding={f} />}
                    </div>
                )}
            </section>

            <section
                role="tabpanel"
                id="finding-panel-reproduction"
                aria-labelledby="finding-tab-reproduction"
                hidden={tab !== "reproduction"}
                className="min-w-0"
            >
                {tab === "reproduction" && (
                    <div className="space-y-5">
                        <div>
                            <h2 className="font-semibold text-lg">Manual reproduction</h2>
                            <p className="text-sm opacity-70 mt-2">
                                {canReproduce
                                    ? "Use Reproduce (3 runs) in the header to request another comparison."
                                    : "Saved reproduction history remains available."}{" "}
                                Viewing results and exporting cURL send no target requests.
                            </p>
                        </div>
                        <ReproductionResult
                            status={f.reproduce_status}
                            attemptId={f.reproduce_attempt_id}
                            result={f.reproduce_result}
                        />
                        <CURLExportButton key={`curl:${safeId}`} kind="finding" id={safeId} />
                    </div>
                )}
            </section>

            {/* Preserve review revisions, drafts and explicit analysis mutations across panel switches. */}
            <section
                role="tabpanel"
                id="finding-panel-assessment"
                aria-labelledby="finding-tab-assessment"
                hidden={tab !== "assessment"}
                className="space-y-5 min-w-0"
            >
                <FindingReview
                    key={`review:${safeId}`}
                    findingId={safeId}
                    campaignId={f.campaign_id}
                    initiallyOpen={location.hash === "#review"}
                    visible={tab === "assessment"}
                    onDirtyChange={setReviewDirty}
                />
                {tab === "assessment" && <FindingFeatures key={`features:${safeId}`} findingId={safeId} />}
                <FindingAnalyses
                    key={`analyses:${safeId}`}
                    findingId={safeId}
                    latest={f.llm_analysis}
                    selectedId={new URLSearchParams(location.search).get("analysis_id") ?? ""}
                    visible={tab === "assessment"}
                />
            </section>

            <section
                role="tabpanel"
                id="finding-panel-history"
                aria-labelledby="finding-tab-history"
                hidden={tab !== "history"}
                className="min-w-0"
            >
                {tab === "history" && (
                    <div className="space-y-5">
                        {/* Metadata */}
                        <div className="card bg-base-200">
                            <div className="card-body p-4 text-sm space-y-2">
                                <h3 className="font-semibold">Metadata</h3>
                                <p>
                                    <span className="opacity-60">Campaign:</span>{" "}
                                    <Link
                                        to={`/campaigns/${f.campaign_id}`}
                                        className="link link-primary font-mono text-xs"
                                    >
                                        {f.campaign_id.slice(0, 8)}
                                    </Link>
                                </p>
                                {f.run_id && (
                                    <p>
                                        <span className="opacity-60">Main run:</span>{" "}
                                        <Link
                                            className="link link-primary font-mono text-xs break-all"
                                            to={`/campaigns/${encodeURIComponent(f.campaign_id)}?campaign_run=${encodeURIComponent(f.run_id)}`}
                                        >
                                            {f.run_id}
                                        </Link>
                                    </p>
                                )}
                                {f.seed_recording_id && (
                                    <p>
                                        <span className="opacity-60">Seed Recording:</span>{" "}
                                        <Link
                                            to={`/recordings/${f.seed_recording_id}`}
                                            className="link link-primary font-mono text-xs"
                                        >
                                            {f.seed_recording_id.slice(0, 8)}
                                        </Link>
                                    </p>
                                )}
                                <p>
                                    <span className="opacity-60">Signature:</span>{" "}
                                    <span className="font-mono text-xs break-all">{f.signature}</span>
                                </p>
                                <p>
                                    <span className="opacity-60">Minimized:</span> {f.minimized ? "Yes" : "No"}
                                </p>
                                <p>
                                    <span className="opacity-60">Created:</span> {formatDateTime(f.created_at)}
                                </p>
                                {f.confirmed_at && (
                                    <p>
                                        <span className="opacity-60">Confirmed:</span> {formatDateTime(f.confirmed_at)}
                                    </p>
                                )}
                            </div>
                        </div>

                        <FindingOccurrences
                            key={`occurrences:${safeId}`}
                            findingId={safeId}
                            campaignId={f.campaign_id}
                        />
                    </div>
                )}
            </section>
        </div>
    );
}
