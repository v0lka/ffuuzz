import type { Campaign } from "@/types/api";
import { ChevronRight, FolderPlus, Trash2 } from "lucide-react";
import { ActionError } from "./ActionError";

export function EndpointTreeMenu({
    position,
    submenuOpen,
    onSubmenuChange,
    campaigns,
    deleting,
    onDeleteRequest,
}: {
    position: { x: number; y: number };
    submenuOpen: boolean;
    onSubmenuChange: (open: boolean) => void;
    campaigns: {
        items: Pick<Campaign, "id" | "name">[];
        adding: boolean;
        loading: boolean;
        fetching: boolean;
        loadingMore: boolean;
        hasMore: boolean;
        error: Error | null;
        onCreate: () => void;
        onSelect: (id: string) => void;
        onRetry: () => void;
        onLoadMore: () => void;
    };
    deleting: boolean;
    onDeleteRequest: () => void;
}) {
    return (
        <div
            className="fixed z-50 bg-base-100 shadow-lg border border-base-300 rounded-lg py-1 min-w-36"
            style={{
                left: position.x,
                top: position.y,
                transform: "translateX(-100%)",
            }}
        >
            <div
                className="relative"
                onMouseEnter={() => onSubmenuChange(true)}
                onMouseLeave={() => onSubmenuChange(false)}
            >
                <button
                    className="w-full text-left px-3 py-1.5 text-sm hover:bg-base-200 flex items-center gap-2 whitespace-nowrap"
                    disabled={campaigns.adding}
                    aria-expanded={submenuOpen}
                    onClick={(e) => {
                        e.stopPropagation();
                        onSubmenuChange(true);
                    }}
                >
                    <FolderPlus size={14} />
                    Add matching recordings
                    <ChevronRight size={12} className="ml-auto" />
                </button>
                {submenuOpen && (
                    <div
                        className="absolute z-50 bg-base-100 shadow-lg border border-base-300 rounded-lg py-1 min-w-40 max-h-60 overflow-y-auto"
                        style={{ right: "100%", top: 0 }}
                    >
                        <button
                            className="w-full text-left px-3 py-1.5 text-sm hover:bg-base-200 truncate font-medium"
                            onClick={(e) => {
                                e.stopPropagation();
                                campaigns.onCreate();
                            }}
                        >
                            + Create campaign
                        </button>
                        {campaigns.items.length > 0 && <div className="border-t border-base-300 my-1" />}
                        {campaigns.items.map((c) => (
                            <button
                                key={c.id}
                                disabled={campaigns.adding}
                                className="w-full text-left px-3 py-1.5 text-sm hover:bg-base-200 truncate"
                                onClick={(e) => {
                                    e.stopPropagation();
                                    campaigns.onSelect(c.id);
                                }}
                            >
                                {c.name}
                            </button>
                        ))}
                        {/* Read failures retain loaded choices and retry the failed page. */}
                        {campaigns.loading && (
                            <p role="status" className="px-3 py-1.5 text-sm">
                                Loading campaigns…
                            </p>
                        )}
                        {campaigns.error && (
                            <div className="px-3 py-1.5 space-y-2">
                                <ActionError error={campaigns.error} action="Could not load campaign choices" />
                                <button
                                    type="button"
                                    className="btn btn-outline btn-xs"
                                    disabled={campaigns.fetching}
                                    onClick={(event) => {
                                        event.stopPropagation();
                                        campaigns.onRetry();
                                    }}
                                >
                                    Retry campaign choices
                                </button>
                            </div>
                        )}
                        {campaigns.hasMore && (
                            <p role="status" className="px-3 py-1.5 text-xs opacity-70">
                                More campaigns are available. Loaded choices are incomplete.
                            </p>
                        )}
                        {campaigns.hasMore && !campaigns.error && (
                            <button
                                type="button"
                                className="w-full text-left px-3 py-1.5 text-sm hover:bg-base-200"
                                disabled={campaigns.fetching}
                                onClick={(event) => {
                                    event.stopPropagation();
                                    campaigns.onLoadMore();
                                }}
                            >
                                {campaigns.loadingMore ? "Loading more campaigns…" : "Load more campaigns"}
                            </button>
                        )}
                        {!campaigns.loading && !campaigns.error && !campaigns.items.length && (
                            <p className="px-3 py-1.5 text-sm opacity-70">No editable campaigns in the loaded pages.</p>
                        )}
                    </div>
                )}
            </div>
            <button
                className="w-full text-left px-3 py-1.5 text-sm text-error hover:bg-base-200 flex items-center gap-2 whitespace-nowrap"
                disabled={deleting}
                onClick={(e) => {
                    e.stopPropagation();
                    onDeleteRequest();
                }}
            >
                <Trash2 size={14} />
                Delete
            </button>
        </div>
    );
}
