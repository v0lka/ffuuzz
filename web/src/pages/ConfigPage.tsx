import { RuntimeSettings } from "@/components/RuntimeSettings";
import { useEffect, useRef, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { Link, useLocation } from "react-router-dom";
import { queryKeys, useConfig, useUpdateConfig } from "@/hooks/queries";
import { getConfig } from "@/api/config";
import { ApiClientError } from "@/api/client";
import { LoadingSpinner } from "@/components/LoadingSpinner";
import { ErrorAlert } from "@/components/ErrorAlert";
import { ActionError } from "@/components/ActionError";
import ConfigForm from "@/components/ConfigForm";
import type { ConfigResponse, ConfigUpdateRequest } from "@/types/api";
import { useSectionScroll } from "@/hooks/useSectionScroll";

export default function ConfigPage() {
    const { pathname, search } = useLocation();
    const config = useConfig();
    const updateMutation = useUpdateConfig();
    const client = useQueryClient();
    const [saved, setSaved] = useState(false);
    const [snapshot, setSnapshot] = useState<ConfigResponse | null>(null);
    const [generation, setGeneration] = useState(0);
    const [busy, setBusy] = useState(false);
    const [needsRevision, setNeedsRevision] = useState(false);
    const [conflict, setConflict] = useState(false);
    const [reloadError, setReloadError] = useState<Error | null>(null);
    const inFlight = useRef(false);

    // Adopt only the initial read. Later cache updates cannot replace an editing baseline.
    useEffect(() => {
        if (!snapshot && config.data) setSnapshot(config.data);
    }, [snapshot, config.data]);

    useSectionScroll({ prefix: "settings-", ready: snapshot !== null });

    // Replace a draft only after an explicit reload or an acknowledged save.
    const loadSnapshot = async () => {
        await client.cancelQueries({ queryKey: queryKeys.config });
        const fresh = await client.fetchQuery({
            queryKey: queryKeys.config,
            queryFn: ({ signal }) => getConfig(signal),
            staleTime: 0,
            retry: false,
        });
        if (!fresh) throw new Error("The server returned no configuration snapshot.");
        setSnapshot(fresh);
        setGeneration((value) => value + 1);
        setNeedsRevision(false);
        setConflict(false);
        setReloadError(null);
        updateMutation.reset();
    };

    // Keep the draft locked through acknowledgement and the fresh post-save revision read.
    const handleSave = async (values: ConfigUpdateRequest) => {
        if (inFlight.current || needsRevision) return;
        inFlight.current = true;
        setBusy(true);
        setSaved(false);
        setReloadError(null);
        let acknowledged = false;
        try {
            await updateMutation.mutateAsync(values);
            acknowledged = true;
            setNeedsRevision(true);
            await loadSnapshot();
            setSaved(true);
        } catch (error) {
            if (acknowledged)
                setReloadError(
                    new Error(
                        "The configuration was saved, but its new revision could not be loaded. Reload before saving again; your draft is still visible.",
                    ),
                );
            else if (error instanceof ApiClientError && error.code === "CONFIG_CHANGED") setConflict(true);
        } finally {
            inFlight.current = false;
            setBusy(false);
        }
    };

    // A conflict never retries a write or adopts a new revision automatically.
    const reload = async () => {
        if (inFlight.current) return;
        inFlight.current = true;
        setBusy(true);
        setSaved(false);
        try {
            await loadSnapshot();
        } catch {
            setReloadError(
                new Error(
                    "The latest configuration could not be loaded. Your draft and its original revision are unchanged.",
                ),
            );
        } finally {
            inFlight.current = false;
            setBusy(false);
        }
    };

    if (!snapshot && config.isLoading) return <LoadingSpinner />;
    if (!snapshot && config.error)
        return (
            <div className="space-y-3">
                <ActionError error={config.error} action="Failed to load configuration" />
                <button
                    type="button"
                    className="btn btn-sm"
                    disabled={config.isFetching}
                    onClick={() => {
                        void config.refetch();
                    }}
                >
                    Retry configuration
                </button>
            </div>
        );
    if (!snapshot) return config.data ? <LoadingSpinner /> : <ErrorAlert message="No configuration data" />;
    const newer = config.data && config.data.revision !== snapshot.revision;

    return (
        <div className="min-w-0 w-full space-y-6">
            <header className="ff-page-header">
                <div className="min-w-0">
                    <p className="ff-page-eyebrow">WORKSPACE / SETTINGS</p>
                    <h1 className="text-2xl font-bold">Settings</h1>
                    <p className="ff-page-intro">
                        Saved changes take effect when FFUUZZ restarts. Compare them with the current running values
                        below.
                    </p>
                </div>
                <span className="badge badge-outline self-start">Restart required for saved changes</span>
            </header>

            {saved && (
                <div role="alert" className="alert alert-success">
                    <svg
                        xmlns="http://www.w3.org/2000/svg"
                        className="h-6 w-6 shrink-0 stroke-current"
                        fill="none"
                        viewBox="0 0 24 24"
                    >
                        <path
                            strokeLinecap="round"
                            strokeLinejoin="round"
                            strokeWidth="2"
                            d="M9 12l2 2 4-4m6 2a9 9 0 11-18 0 9 9 0 0118 0z"
                        />
                    </svg>
                    <span>Configuration saved. Changes take effect on next restart.</span>
                </div>
            )}

            {(conflict || needsRevision || newer || reloadError || config.error) && (
                <section
                    aria-label="Configuration version"
                    className="border border-warning rounded-box p-3 space-y-3 text-sm"
                >
                    {conflict && (
                        <p role="status">
                            The saved configuration changed (CONFIG_CHANGED). Your draft and original version are kept.
                            Review your edits before reloading.
                        </p>
                    )}
                    {!conflict && newer && (
                        <p role="status">
                            A different saved version is available. Background updates have not changed your draft or
                            its original version.
                        </p>
                    )}
                    <ActionError error={reloadError} action="Configuration version" />
                    {!reloadError && (
                        <ActionError error={config.error} action="Could not refresh the saved configuration" />
                    )}
                    <p>Loading the latest configuration discards the current draft.</p>
                    <button
                        type="button"
                        className="btn btn-outline btn-sm"
                        disabled={busy}
                        onClick={() => {
                            void reload();
                        }}
                    >
                        Load latest configuration and discard draft
                    </button>
                </section>
            )}

            <div className="ff-settings-layout">
                <nav aria-label="Settings sections" className="ff-settings-nav">
                    <p className="ff-page-eyebrow">ON THIS PAGE</p>
                    <Link to={{ pathname, search, hash: "#settings-application" }} preventScrollReset>
                        <strong>Application</strong>
                        <span>Connections, storage and limits</span>
                    </Link>
                    <Link to={{ pathname, search, hash: "#settings-models" }} preventScrollReset>
                        <strong>Models</strong>
                        <span>Local AI and model preparation</span>
                    </Link>
                    <Link to={{ pathname, search, hash: "#settings-runtime" }} preventScrollReset>
                        <strong>Running state</strong>
                        <span>Effective values and their sources</span>
                    </Link>
                    <p className="text-xs opacity-70 px-3 mt-3">
                        One draft across all sections. Saving updates the configuration file.
                    </p>
                </nav>
                <div className="min-w-0 space-y-6">
                    {/* A pending write locks the draft; editing clears stale save feedback. */}
                    <ConfigForm
                        key={generation}
                        config={snapshot}
                        isPending={busy}
                        saveDisabled={needsRevision}
                        submitError={updateMutation.error}
                        onSave={(values) => {
                            void handleSave(values);
                        }}
                        onEdit={() => {
                            setSaved(false);
                            if (!updateMutation.isPending) updateMutation.reset();
                        }}
                    />
                    <div id="settings-runtime" className="ff-settings-section">
                        <RuntimeSettings saved={snapshot} />
                    </div>
                </div>
            </div>
        </div>
    );
}
