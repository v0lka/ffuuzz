import { getAPIAccessRevision, isAPIAuthRequired, useAPIAccessRevision } from "@/api/access";
import { ApiClientError } from "@/api/client";
import { exportRecordings, type RecordingFilter } from "@/api/recordings";
import { ActionError } from "@/components/ActionError";
import { BrowserCapture } from "@/components/BrowserCapture";
import { CaptureStatus } from "@/components/CaptureStatus";
import { ConfirmDialog } from "@/components/ConfirmDialog";
import { EmptyState } from "@/components/EmptyState";
import type { EndpointFilter } from "@/components/EndpointTree";
import { EndpointTree } from "@/components/EndpointTree";
import { ErrorAlert } from "@/components/ErrorAlert";
import { ImportPanel } from "@/components/ImportDialog";
import { PaginatedResults } from "@/components/PaginatedResults";
import { RecordingsTable } from "@/components/RecordingsTable";
import { TrafficActivityLinks } from "@/components/TrafficActivity";
import { TrafficNextSteps } from "@/components/TrafficNextSteps";
import { TrafficWelcome } from "@/components/TrafficWelcome";
import { useBrowserCaptureAttempt, useBrowserCaptureSession } from "@/hooks/browserCapture";
import { useDeleteRecording, useRecordings } from "@/hooks/queries";
import { useTrafficActivity } from "@/hooks/trafficActivity";
import { browserCaptureActive } from "@/types/browserCapture";
import { targetOrigin } from "@/utils/target";
import { trafficWorkspace } from "@/utils/trafficWorkspace";
import { Disc3, Download, X } from "lucide-react";
import { useCallback, useEffect, useLayoutEffect, useRef, useState, type CSSProperties } from "react";
import { Link, useSearchParams } from "react-router-dom";

const PAGE_SIZE = 20;
const LS_TREE_WIDTH_KEY = "ffuuzz:tree-width";
const DEFAULT_TREE_WIDTH = 288;
const MIN_TREE_WIDTH = 200;
const MAX_TREE_WIDTH = 600;

function loadTreeWidth(): number {
    try {
        const raw = localStorage.getItem(LS_TREE_WIDTH_KEY);
        if (raw) {
            const n = parseInt(raw, 10);
            if (n >= MIN_TREE_WIDTH && n <= MAX_TREE_WIDTH) return n;
        }
    } catch {
        // ignore
    }
    return DEFAULT_TREE_WIDTH;
}

export default function RecordingsPage() {
    const [params] = useSearchParams();
    const workspace = trafficWorkspace(params);
    const library = workspace === "library";
    const headings = {
        library: [
            "Saved requests",
            "All collected HTTP requests. Open a recording, review its purpose, and choose how to test it.",
        ],
        browser: [
            "Browser",
            "Browse the target yourself. FFUUZZ records HTTP requests in an isolated test browser profile.",
        ],
        import: [
            "Import",
            "Upload recorded traffic or an API description. The requests will appear in the shared library.",
        ],
        proxy: [
            "Proxy",
            "Route your application's HTTP traffic through the main FFUUZZ proxy and monitor its capture status.",
        ],
    };
    const [offset, setOffset] = useState(0);
    const [host, setHost] = useState("");
    const [deleteId, setDeleteId] = useState<string | null>(null);
    const [treeFilter, setTreeFilter] = useState<EndpointFilter | null>(null);
    const [treeWidth, setTreeWidth] = useState(loadTreeWidth);
    const [isDragging, setIsDragging] = useState(false);
    const [exporting, setExporting] = useState(false);
    const [exportFailure, setExportFailure] = useState<{ params: RecordingFilter; error: Error } | null>(null);
    const exportFlight = useRef<{ controller: AbortController; revision: number } | null>(null);
    const accessRevision = useAPIAccessRevision();
    const dragRef = useRef<{ startX: number; startWidth: number } | null>(null);
    const treeWidthRef = useRef(treeWidth);
    treeWidthRef.current = treeWidth;

    // List and export use the same selected origin, without narrowing manual host searches.
    const recordingFilter: RecordingFilter = {
        scheme: treeFilter?.scheme,
        host: treeFilter?.host || host || undefined,
        port: treeFilter?.port,
        path_prefix: treeFilter?.pathPrefix || undefined,
    };
    const { data, isLoading, error } = useRecordings({ ...recordingFilter, limit: PAGE_SIZE, offset });
    const activity = useTrafficActivity();
    const attempt = useBrowserCaptureAttempt();
    // BrowserCapture owns the request; the welcome screen only observes its cached result.
    const owned = useBrowserCaptureSession(attempt?.id ?? "", false);
    const needsBrowserControls =
        attempt?.phase === "sending" ||
        attempt?.phase === "unknown" ||
        (attempt?.phase === "accepted" && (!owned.data || owned.isError || browserCaptureActive(owned.data)));
    const browserVisible = workspace === "browser" || (library && !!needsBrowserControls);
    const showWelcome =
        !needsBrowserControls &&
        offset === 0 &&
        !host &&
        !treeFilter &&
        !error &&
        data?.length === 0 &&
        activity.isSuccess &&
        !activity.data?.length &&
        !params.get("capture") &&
        !params.get("browser_session");
    const deleteMutation = useDeleteRecording();

    // Retain the submitted ID after the confirmation closes or filters change.
    const handleDelete = (id: string) => {
        if (deleteMutation.isPending) return;
        setDeleteId(null);
        deleteMutation.mutate(id);
    };

    const handleTreeFilterChange = (filter: EndpointFilter | null) => {
        setTreeFilter(filter);
        setOffset(0);
    };

    // Drag handle logic
    const handleDragStart = useCallback(
        (e: React.MouseEvent) => {
            e.preventDefault();
            dragRef.current = { startX: e.clientX, startWidth: treeWidth };
            setIsDragging(true);
        },
        [treeWidth],
    );

    useEffect(() => {
        if (!isDragging) return;
        const handleMouseMove = (e: MouseEvent) => {
            if (!dragRef.current) return;
            const deltaX = dragRef.current.startX - e.clientX;
            const newWidth = Math.min(MAX_TREE_WIDTH, Math.max(MIN_TREE_WIDTH, dragRef.current.startWidth + deltaX));
            setTreeWidth(newWidth);
        };
        const handleMouseUp = () => {
            setIsDragging(false);
            dragRef.current = null;
            try {
                localStorage.setItem(LS_TREE_WIDTH_KEY, String(treeWidthRef.current));
            } catch {
                /* quota or privacy mode */
            }
        };
        document.addEventListener("mousemove", handleMouseMove);
        document.addEventListener("mouseup", handleMouseUp);
        document.body.classList.add("select-none");
        return () => {
            document.removeEventListener("mousemove", handleMouseMove);
            document.removeEventListener("mouseup", handleMouseUp);
            document.body.classList.remove("select-none");
        };
    }, [isDragging]);

    // Release an obsolete download before a new access context can retry it.
    useLayoutEffect(() => {
        const request = exportFlight.current;
        if (!request || request.revision === accessRevision) return;
        exportFlight.current = null;
        request.controller.abort();
        setExporting(false);
    }, [accessRevision]);
    useLayoutEffect(
        () => () => {
            exportFlight.current?.controller.abort();
            exportFlight.current = null;
        },
        [],
    );

    // Keep a failed download's filter for an explicit retry, even after selection changes.
    const handleExport = async (params: RecordingFilter = recordingFilter) => {
        if (exportFlight.current || isAPIAuthRequired()) return;
        const request = { controller: new AbortController(), revision: getAPIAccessRevision() };
        exportFlight.current = request;
        setExporting(true);
        setExportFailure(null);
        try {
            await exportRecordings(params, request.controller.signal);
        } catch (cause) {
            if (exportFlight.current === request)
                setExportFailure({
                    params,
                    error:
                        cause instanceof Error ? cause : new Error("The recordings download could not be completed."),
                });
        } finally {
            if (exportFlight.current === request) {
                exportFlight.current = null;
                setExporting(false);
            }
        }
    };

    return (
        <div className="min-w-0 w-full space-y-6">
            <header className="ff-page-header">
                <div className="min-w-0">
                    <p className="ff-page-eyebrow">01 / INPUT · HTTP</p>
                    <h1 className="text-2xl font-bold">{headings[workspace][0]}</h1>
                    <p className="ff-page-intro">{headings[workspace][1]}</p>
                </div>
                {library && (
                    <div className="ff-page-actions">
                        <button
                            type="button"
                            className="btn btn-outline btn-sm"
                            onClick={() => {
                                void handleExport();
                            }}
                            disabled={exporting || !data?.length}
                        >
                            <Download size={16} aria-hidden="true" />
                            {exporting ? "Exporting..." : "Export"}
                        </button>
                    </div>
                )}
            </header>

            {exportFailure && (
                <div className="space-y-2">
                    <ActionError error={exportFailure.error} action="Could not export recordings" />
                    <button
                        type="button"
                        className="btn btn-outline btn-sm"
                        disabled={exporting}
                        onClick={() => {
                            void handleExport(exportFailure.params);
                        }}
                    >
                        Retry export
                    </button>
                </div>
            )}

            {library && showWelcome && <TrafficWelcome />}
            <section aria-label="HTTP traffic collection" className="space-y-3">
                <TrafficActivityLinks
                    data={activity.data}
                    stale={activity.isError}
                    browserSession={params.get("browser_session") ?? undefined}
                />
                {/* Keep the command owner and its drafts mounted when changing collection modes. */}
                <div hidden={!browserVisible} className={!browserVisible ? "hidden" : undefined}>
                    <BrowserCapture standalone={workspace === "browser"} visible={browserVisible} />
                </div>
                <div hidden={workspace !== "import"} className={workspace !== "import" ? "hidden" : undefined}>
                    <ImportPanel />
                </div>
                {/* Process-wide capture acknowledgements stay independent of catalogue filters. */}
                {workspace === "proxy" && (
                    <p className="ff-form-note text-sm max-w-3xl">
                        Use the proxy address from the running server's settings. For HTTPS, trust the FFUUZZ CA
                        certificate in your test client.{" "}
                        <Link to="/config" className="link link-primary">
                            Open settings
                        </Link>
                    </p>
                )}
                {(library || workspace === "proxy") && <CaptureStatus compact={library} />}
            </section>
            {!library && <TrafficNextSteps />}

            <div hidden={!library} className={library ? "flex min-w-0 flex-col xl:flex-row gap-4" : "hidden"}>
                <section aria-label="Saved HTTP recordings" className="flex-1 min-w-0 space-y-4">
                    <div className="flex items-start justify-between gap-3 flex-wrap">
                        <div>
                            <h2 className="text-lg font-semibold">Saved HTTP recordings</h2>
                            <p className="text-xs opacity-70 mt-1">
                                Open a recording to inspect requests and choose how it will be replayed.
                            </p>
                        </div>
                    </div>
                    <div className="ff-check-choices" aria-label="Choose a testing method">
                        <div>
                            <h3 className="font-semibold text-sm">Choose a testing method</h3>
                            <p className="text-xs opacity-70 mt-1">
                                Both options let you choose the inputs and testing scope.
                            </p>
                        </div>
                        <Link to="/autopilot" className="ff-check-choice">
                            <strong>Autopilot</strong>
                            <span>Set a goal, select requests, and approve the plan.</span>
                        </Link>
                        <Link to="/campaigns/new" className="ff-check-choice">
                            <strong>Set up a campaign</strong>
                            <span>Configure a campaign and start it yourself.</span>
                        </Link>
                    </div>

                    {/* Filters */}
                    <div className="flex items-center gap-2 flex-wrap">
                        <input
                            type="text"
                            placeholder="Filter by..."
                            aria-label="Filter recordings by host"
                            className="input input-bordered input-sm w-full max-w-xs"
                            value={host}
                            onChange={(e) => {
                                setHost(e.target.value);
                                setOffset(0);
                            }}
                        />
                        {treeFilter && (
                            <div className="badge badge-primary h-auto max-w-full whitespace-normal break-all py-1 gap-1">
                                {treeFilter.pathPrefix || targetOrigin(treeFilter)}
                                <button
                                    type="button"
                                    aria-label="Clear endpoint filter"
                                    onClick={() => handleTreeFilterChange(null)}
                                    className="hover:text-primary-content/70"
                                >
                                    <X size={12} />
                                </button>
                            </div>
                        )}
                    </div>

                    {/* Page navigation remains available outside every result-state branch. */}
                    <PaginatedResults
                        offset={offset}
                        limit={PAGE_SIZE}
                        count={data?.length ?? 0}
                        isLoading={isLoading}
                        onPageChange={setOffset}
                        error={
                            error ? (
                                <ErrorAlert
                                    message={
                                        error instanceof ApiClientError ? error.message : "Failed to load recordings"
                                    }
                                />
                            ) : undefined
                        }
                        empty={
                            <EmptyState
                                icon={<Disc3 size={48} />}
                                title="No recordings yet"
                                description={
                                    showWelcome
                                        ? "Saved requests will appear here."
                                        : "Record requests in the test browser, configure a crawl, import HAR, OpenAPI / Swagger or FFUUZZ files, or use the main proxy."
                                }
                                action={
                                    !showWelcome && (
                                        <Link className="btn btn-primary btn-sm" to="/recordings?capture=import">
                                            Import
                                        </Link>
                                    )
                                }
                            />
                        }
                    >
                        <div className="overflow-x-auto">
                            <RecordingsTable
                                data={data}
                                deleting={deleteMutation.isPending}
                                onDeleteRequest={setDeleteId}
                            />
                        </div>
                    </PaginatedResults>

                    {/* Delete confirmation */}
                    {deleteMutation.isPending && (
                        <p role="status" className="text-sm">
                            Deleting recording {deleteMutation.variables}…
                        </p>
                    )}
                    {deleteMutation.error && (
                        <div className="space-y-2">
                            <ActionError
                                error={deleteMutation.error}
                                action={`Could not delete recording ${deleteMutation.variables}`}
                            />
                            {deleteMutation.variables && (
                                <button
                                    type="button"
                                    className="btn btn-outline btn-sm"
                                    disabled={deleteMutation.isPending}
                                    onClick={() => {
                                        if (deleteMutation.variables) handleDelete(deleteMutation.variables);
                                    }}
                                >
                                    Retry recording deletion
                                </button>
                            )}
                        </div>
                    )}
                    {deleteId && (
                        <ConfirmDialog
                            title="Delete Recording"
                            message="This recording will be permanently deleted. This cannot be undone."
                            confirmLabel="Delete"
                            onConfirm={() => handleDelete(deleteId)}
                            onCancel={() => setDeleteId(null)}
                        />
                    )}
                </section>

                {/* Drag handle */}
                <div
                    className={`hidden xl:block w-1 cursor-col-resize shrink-0 rounded transition-colors ${isDragging ? "bg-primary/40" : "hover:bg-primary/20"}`}
                    onMouseDown={handleDragStart}
                />

                {/* Endpoint tree panel */}
                <div
                    className="min-w-0 w-full xl:shrink-0 xl:w-[var(--tree-panel-width)]"
                    style={{ "--tree-panel-width": `${treeWidth}px` } as CSSProperties}
                >
                    <EndpointTree
                        onFilterChange={handleTreeFilterChange}
                        activeFilter={treeFilter}
                        className="min-w-0 w-full"
                    />
                </div>
            </div>
        </div>
    );
}
