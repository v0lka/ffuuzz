import { ConfirmDialog } from "@/components/ConfirmDialog";
import { EndpointTreeMenu } from "@/components/EndpointTreeMenu";
import { InputDialog } from "@/components/InputDialog";
import {
    useAddRecordingsToCampaign,
    useCampaignChoices,
    useDeleteRecordingsByPrefix,
    useQuickCreateCampaign,
    useRecordingsTree,
} from "@/hooks/queries";
import type { Campaign, CampaignStatus } from "@/types/api";
import type { ContextMenuState, EndpointFilter } from "@/types/endpointTree";
import { endpointRows, type EndpointRow } from "@/utils/endpointRows";
import { targetOrigin } from "@/utils/target";
import { useCallback, useEffect, useMemo, useState } from "react";
import { ActionError } from "./ActionError";
import { CampaignCreationStatus } from "./CampaignCreationStatus";
import { EndpointTreeRow } from "./EndpointTreeRow";
import { WindowedList } from "./WindowedList";
export type { EndpointFilter } from "@/types/endpointTree";

interface EndpointTreeProps {
    onFilterChange: (filter: EndpointFilter | null) => void;
    activeFilter: EndpointFilter | null;
    className?: string;
    style?: React.CSSProperties;
}

const LS_EXPANDED_KEY = "ffuuzz:tree-expanded";

function loadExpanded(): Set<string> {
    try {
        const raw = localStorage.getItem(LS_EXPANDED_KEY);
        if (raw) {
            const arr = JSON.parse(raw) as string[];
            return new Set(arr);
        }
    } catch {
        // ignore
    }
    return new Set();
}

const INACTIVE_STATUSES: Set<CampaignStatus> = new Set(["CREATED", "STOPPED", "FINISHED", "FAILED"]);

export function EndpointTree({ onFilterChange, activeFilter, className, style }: EndpointTreeProps) {
    const treeQuery = useRecordingsTree();
    const tree = treeQuery.data;
    const deleteMutation = useDeleteRecordingsByPrefix();
    const [expanded, setExpanded] = useState<Set<string>>(loadExpanded);
    const [contextMenu, setContextMenu] = useState<ContextMenuState | null>(null);
    const [confirmDelete, setConfirmDelete] = useState<ContextMenuState | null>(null);
    const [campaignSubmenu, setCampaignSubmenu] = useState(false);
    const [newCampaignCtx, setNewCampaignCtx] = useState<ContextMenuState | null>(null);
    const visibleRows = useMemo(() => endpointRows(tree ?? [], expanded), [tree, expanded]);

    // Keep older campaigns reachable through the existing bounded choice pages.
    const campaignChoices = useCampaignChoices();
    const addRecordingsMutation = useAddRecordingsToCampaign();
    const quickCreateMutation = useQuickCreateCampaign();
    const [quickName, setQuickName] = useState("");
    const inactiveCampaigns = (campaignChoices.data?.pages.flat() ?? []).filter((c: Campaign) =>
        INACTIVE_STATUSES.has(c.status),
    );

    // Persist expanded state to localStorage
    useEffect(() => {
        try {
            localStorage.setItem(LS_EXPANDED_KEY, JSON.stringify([...expanded]));
        } catch {
            /* quota or privacy mode */
        }
    }, [expanded]);

    // Close context menu on click-away
    useEffect(() => {
        if (!contextMenu) return;
        const handler = () => {
            setContextMenu(null);
            setCampaignSubmenu(false);
        };
        document.addEventListener("click", handler);
        return () => document.removeEventListener("click", handler);
    }, [contextMenu]);

    const toggleExpand = useCallback((key: string) => {
        setExpanded((prev) => {
            const next = new Set(prev);
            if (next.has(key)) {
                next.delete(key);
            } else {
                next.add(key);
            }
            return next;
        });
    }, []);

    const handleLeftClick = (filter: EndpointFilter) => {
        if (
            activeFilter &&
            activeFilter.scheme === filter.scheme &&
            activeFilter.host === filter.host &&
            activeFilter.port === filter.port &&
            activeFilter.pathPrefix === filter.pathPrefix
        ) {
            onFilterChange(null);
        } else {
            onFilterChange(filter);
        }
    };

    const handleRightClick = (e: React.MouseEvent, ctx: ContextMenuState) => {
        e.preventDefault();
        setContextMenu(ctx);
        setCampaignSubmenu(false);
    };

    const handleDelete = () => {
        if (!confirmDelete || deleteMutation.isPending) return;
        deleteMutation.mutate({
            scheme: confirmDelete.scheme,
            host: confirmDelete.host,
            port: confirmDelete.port,
            path_prefix: confirmDelete.pathPrefix || undefined,
        });
        setConfirmDelete(null);
        onFilterChange(null);
    };

    const handleAddToCampaign = (campaignId: string) => {
        if (!contextMenu || addRecordingsMutation.isPending) return;
        addRecordingsMutation.mutate({
            campaignId,
            filter: {
                scheme: contextMenu.scheme,
                host: contextMenu.host,
                port: contextMenu.port,
                path_prefix: contextMenu.pathPrefix || undefined,
            },
        });
        setContextMenu(null);
        setCampaignSubmenu(false);
    };

    const handleNewCampaignClick = () => {
        if (quickCreateMutation.data) {
            quickCreateMutation.newAttempt();
            setQuickName("");
        }
        setNewCampaignCtx(contextMenu);
        setContextMenu(null);
        setCampaignSubmenu(false);
    };

    const handleQuickCreate = (name: string) => {
        if (!newCampaignCtx) return;
        setQuickName(name);
        quickCreateMutation.mutate(
            {
                name,
                filter: {
                    scheme: newCampaignCtx.scheme,
                    host: newCampaignCtx.host,
                    port: newCampaignCtx.port,
                    path_prefix: newCampaignCtx.pathPrefix || undefined,
                },
            },
            {
                onSuccess: () => {
                    setNewCampaignCtx(null);
                },
            },
        );
    };
    const creationStatus = (
        <CampaignCreationStatus
            {...quickCreateMutation}
            campaignId={quickCreateMutation.data?.id}
            onRetry={() => {
                void quickCreateMutation
                    .retry()
                    .then(() => {
                        setNewCampaignCtx(null);
                    })
                    .catch(() => {});
            }}
            onNewAttempt={() => {
                quickCreateMutation.newAttempt();
            }}
            onPause={quickCreateMutation.pause}
        />
    );

    const isActive = (filter: EndpointFilter) =>
        activeFilter !== null &&
        activeFilter.scheme === filter.scheme &&
        activeFilter.host === filter.host &&
        activeFilter.port === filter.port &&
        activeFilter.pathPrefix === filter.pathPrefix;

    // Mutation variables preserve the failed prefix after menus and dialogs close.
    const deleteScope = deleteMutation.variables
        ? `${targetOrigin(deleteMutation.variables)}${deleteMutation.variables.path_prefix ?? ""}`
        : "selected recordings";
    const addScope = addRecordingsMutation.variables
        ? `${targetOrigin(addRecordingsMutation.variables.filter)}${addRecordingsMutation.variables.filter.path_prefix ?? ""}`
        : "selected recordings";

    // Both layouts use the same row; only their interaction and spacing differ.
    const renderRow = (row: EndpointRow, windowed: boolean) => {
        const filter = {
            scheme: row.origin.scheme,
            host: row.origin.host,
            port: row.origin.port,
            pathPrefix: row.path,
        };
        return (
            <EndpointTreeRow
                key={row.key}
                row={row}
                windowed={windowed}
                expanded={expanded.has(row.key)}
                active={isActive(filter)}
                toggleExpand={toggleExpand}
                onLeftClick={handleLeftClick}
                onRightClick={handleRightClick}
            />
        );
    };

    return (
        <div className={`border-l border-base-300 pl-4 h-full flex flex-col ${className ?? ""}`} style={style}>
            <div className="flex flex-wrap items-center justify-between gap-2 mb-2">
                <h3 className="text-sm font-semibold">Endpoints</h3>
                <button
                    type="button"
                    className="btn btn-ghost btn-xs"
                    disabled={treeQuery.isFetching}
                    onClick={() => {
                        void treeQuery.refetch({ cancelRefetch: false });
                    }}
                >
                    Refresh loaded endpoints
                </button>
            </div>

            {tree && (
                <p role="status" className="text-xs opacity-70 mb-2">
                    {treeQuery.hasNextPage
                        ? "Partial tree. More endpoints are available."
                        : "All currently available pages loaded."}{" "}
                    Counts cover loaded pages only.
                </p>
            )}
            <p className="text-xs opacity-70 mb-2">
                Prefix actions use all matching recordings on the server, including endpoints outside the loaded pages.
            </p>
            {deleteMutation.isPending && (
                <p role="status" className="text-xs mb-2">
                    Deleting recordings for {deleteScope}…
                </p>
            )}
            {deleteMutation.error && (
                <div className="space-y-2 mb-2">
                    <ActionError
                        error={deleteMutation.error}
                        action={`Could not delete recordings for ${deleteScope}`}
                    />
                    {deleteMutation.variables && (
                        <button
                            type="button"
                            className="btn btn-outline btn-xs"
                            disabled={deleteMutation.isPending}
                            onClick={() => {
                                if (deleteMutation.variables) deleteMutation.mutate(deleteMutation.variables);
                            }}
                        >
                            Retry deletion
                        </button>
                    )}
                </div>
            )}
            {addRecordingsMutation.isPending && (
                <p role="status" className="text-xs mb-2">
                    Adding recordings for {addScope} to campaign {addRecordingsMutation.variables?.campaignId}…
                </p>
            )}
            {addRecordingsMutation.error && (
                <div className="space-y-2 mb-2">
                    <ActionError
                        error={addRecordingsMutation.error}
                        action={`Could not add recordings for ${addScope} to campaign ${addRecordingsMutation.variables?.campaignId}`}
                    />
                    {addRecordingsMutation.variables && (
                        <button
                            type="button"
                            className="btn btn-outline btn-xs"
                            disabled={addRecordingsMutation.isPending}
                            onClick={() => {
                                if (addRecordingsMutation.variables)
                                    addRecordingsMutation.mutate(addRecordingsMutation.variables);
                            }}
                        >
                            Retry adding recordings
                        </button>
                    )}
                </div>
            )}
            {treeQuery.error && (
                <div role="alert" className="text-xs text-warning space-y-2 mb-2">
                    <p>
                        {tree
                            ? "Could not refresh or extend the tree. Previously loaded endpoints remain visible."
                            : "Could not load endpoints."}
                    </p>
                    <button
                        type="button"
                        className="btn btn-outline btn-xs"
                        disabled={treeQuery.isFetching}
                        onClick={() => {
                            if (treeQuery.isFetchNextPageError) void treeQuery.fetchNextPage({ cancelRefetch: false });
                            else void treeQuery.refetch({ cancelRefetch: false });
                        }}
                    >
                        {treeQuery.isFetchNextPageError ? "Retry next endpoint page" : "Retry endpoint tree"}
                    </button>
                </div>
            )}

            {treeQuery.isLoading ? (
                <p role="status" className="text-xs opacity-70">
                    Loading endpoints…
                </p>
            ) : treeQuery.error && !tree ? null : !tree || tree.length === 0 ? (
                <p className="text-xs text-base-content/50">No endpoints</p>
            ) : visibleRows.length > 1000 ? (
                // Loaded pages keep only a small visible window mounted for large trees.
                <WindowedList
                    items={visibleRows}
                    label="Recorded endpoints"
                    height={384}
                    rowHeight={28}
                    itemKey={(row) => row.key}
                    renderItem={(row) => renderRow(row, true)}
                />
            ) : (
                <div className="text-xs flex-1 overflow-y-auto">{visibleRows.map((row) => renderRow(row, false))}</div>
            )}
            {treeQuery.hasNextPage && !treeQuery.isFetchNextPageError && (
                <button
                    type="button"
                    className="btn btn-outline btn-sm mt-3"
                    disabled={treeQuery.isFetching}
                    onClick={() => {
                        void treeQuery.fetchNextPage({ cancelRefetch: false });
                    }}
                >
                    {treeQuery.isFetchingNextPage ? "Loading endpoint page…" : "Load more endpoints"}
                </button>
            )}

            {/* Context menu */}
            {contextMenu && (
                <EndpointTreeMenu
                    position={contextMenu}
                    submenuOpen={campaignSubmenu}
                    onSubmenuChange={setCampaignSubmenu}
                    campaigns={{
                        items: inactiveCampaigns,
                        adding: addRecordingsMutation.isPending,
                        loading: campaignChoices.isLoading,
                        fetching: campaignChoices.isFetching,
                        loadingMore: campaignChoices.isFetchingNextPage,
                        hasMore: campaignChoices.hasNextPage,
                        error: campaignChoices.error,
                        onCreate: handleNewCampaignClick,
                        onSelect: handleAddToCampaign,
                        onRetry: () => {
                            if (campaignChoices.isFetchNextPageError)
                                void campaignChoices.fetchNextPage({ cancelRefetch: false });
                            else void campaignChoices.refetch({ cancelRefetch: false });
                        },
                        onLoadMore: () => {
                            void campaignChoices.fetchNextPage({ cancelRefetch: false });
                        },
                    }}
                    deleting={deleteMutation.isPending}
                    onDeleteRequest={() => {
                        setConfirmDelete(contextMenu);
                        setContextMenu(null);
                    }}
                />
            )}

            {/* Confirm delete dialog */}
            {confirmDelete && (
                <ConfirmDialog
                    title="Delete Recordings"
                    message={`Delete all recordings for "${confirmDelete.label}", including matches outside the loaded pages? This cannot be undone.`}
                    confirmLabel="Delete"
                    onConfirm={handleDelete}
                    onCancel={() => setConfirmDelete(null)}
                />
            )}

            {!newCampaignCtx && creationStatus}
            {newCampaignCtx && (
                <InputDialog
                    title="Create campaign from prefix"
                    label="Campaign name"
                    placeholder="Enter campaign name"
                    confirmLabel="Create"
                    initialValue={quickName}
                    disabled={quickCreateMutation.isPending || !!quickCreateMutation.attempt}
                    readOnly={quickCreateMutation.isPending || !!quickCreateMutation.attempt}
                    onConfirm={handleQuickCreate}
                    onCancel={() => {
                        quickCreateMutation.pause();
                        setNewCampaignCtx(null);
                    }}
                >
                    <p className="text-sm break-words">
                        Uses all recordings matching{" "}
                        <strong className="font-mono break-all">
                            {targetOrigin(newCampaignCtx)}
                            {newCampaignCtx.pathPrefix || "/"}
                        </strong>
                        , including matches outside the loaded pages. Review the campaign settings before starting it.
                    </p>
                    {creationStatus}
                </InputDialog>
            )}
        </div>
    );
}
