import { ActionError } from "@/components/ActionError";
import { LoadingSpinner } from "@/components/LoadingSpinner";
import { formatDateTime } from "@/components/TimeAgo";
import type { useCampaignConfig } from "@/hooks/queries";
import type { Campaign } from "@/types/api";
import { type CampaignWorkspaceTab } from "@/utils/campaignWorkspace";
import { lazy, Suspense } from "react";
import { Link } from "react-router-dom";

// Configuration JSON is needed only after opening its tab.
const JsonViewer = lazy(() => import("@/components/JsonViewer").then((module) => ({ default: module.JsonViewer })));

export function CampaignParametersPanel({
    tab,
    c,
    config,
}: {
    tab: CampaignWorkspaceTab;
    c: Campaign;
    config: ReturnType<typeof useCampaignConfig>;
}) {
    return (
        <section
            role="tabpanel"
            id="campaign-panel-parameters"
            aria-labelledby="campaign-tab-parameters"
            hidden={tab !== "parameters"}
            className="min-w-0"
        >
            {tab === "parameters" && (
                <div className="grid gap-5 min-w-0 xl:grid-cols-[minmax(0,1fr)_minmax(16rem,22rem)]">
                    <div className="min-w-0 space-y-3">
                        <h2 className="font-semibold text-lg">Saved configuration</h2>
                        {/* Configuration read failures never masquerade as absent configuration. */}
                        {config.error && (
                            <div className="space-y-2">
                                <ActionError
                                    error={config.error}
                                    action={
                                        config.data
                                            ? "Could not refresh configuration; showing the last available configuration"
                                            : "Could not load configuration"
                                    }
                                />
                                <button
                                    type="button"
                                    className="btn btn-outline btn-sm"
                                    disabled={config.isFetching}
                                    onClick={() => {
                                        void config.refetch();
                                    }}
                                >
                                    Retry configuration
                                </button>
                            </div>
                        )}
                        {config.isLoading ? (
                            <LoadingSpinner />
                        ) : config.data ? (
                            <Suspense fallback={<LoadingSpinner />}>
                                <JsonViewer data={config.data} />
                            </Suspense>
                        ) : !config.error ? (
                            <p className="text-sm opacity-60">Config not available</p>
                        ) : null}
                    </div>
                    <div className="card bg-base-200 min-w-0 self-start">
                        <h2 className="font-semibold px-4 pt-4">Campaign information</h2>
                        <div className="card-body p-4 text-sm space-y-2">
                            <p>
                                <span className="opacity-60">ID:</span>{" "}
                                <span className="font-mono break-all">{c.id}</span>
                            </p>
                            <p>
                                <span className="opacity-60">Created:</span> {formatDateTime(c.created_at)}
                            </p>
                            {c.started_at && (
                                <p>
                                    <span className="opacity-60">Started:</span> {formatDateTime(c.started_at)}
                                </p>
                            )}
                            {c.finished_at && (
                                <p>
                                    <span className="opacity-60">Finished:</span> {formatDateTime(c.finished_at)}
                                </p>
                            )}
                            {c.recording_ids && c.recording_ids.length > 0 && (
                                <div>
                                    <span className="opacity-60">Recordings:</span>
                                    <ul className="list-disc list-inside ml-2">
                                        {c.recording_ids.map((rid) => (
                                            <li key={rid}>
                                                <Link
                                                    to={`/recordings/${rid}`}
                                                    className="link link-primary font-mono text-xs"
                                                >
                                                    {rid.slice(0, 8)}
                                                </Link>
                                            </li>
                                        ))}
                                    </ul>
                                </div>
                            )}
                        </div>
                    </div>
                </div>
            )}
        </section>
    );
}
