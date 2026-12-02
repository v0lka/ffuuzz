import type { ContextMenuState, EndpointFilter } from "@/types/endpointTree";
import { type EndpointRow } from "@/utils/endpointRows";
import { ChevronDown, ChevronRight, FileText, Folder, Globe } from "lucide-react";

// Ordinary rows own selection; windowed labels handle it without a row click.
export function EndpointTreeRow({
    row,
    windowed,
    expanded,
    active,
    toggleExpand,
    onLeftClick,
    onRightClick,
}: {
    row: EndpointRow;
    windowed: boolean;
    expanded: boolean;
    active: boolean;
    toggleExpand: (key: string) => void;
    onLeftClick: (filter: EndpointFilter) => void;
    onRightClick: (event: React.MouseEvent, ctx: ContextMenuState) => void;
}) {
    const filter: EndpointFilter = {
        scheme: row.origin.scheme,
        host: row.origin.host,
        port: row.origin.port,
        pathPrefix: row.path,
    };
    const label = row.path || row.origin.origin;
    const Icon = row.depth === 0 ? Globe : row.hasChildren ? Folder : FileText;
    const spacing = windowed
        ? "h-7 min-w-0"
        : `py-0.5 px-1 cursor-pointer select-none ${row.depth === 0 ? "mt-1 first:mt-0" : ""}`;
    const indent = windowed
        ? { paddingLeft: Math.min(row.depth, 12) * 8 }
        : row.depth > 0
          ? { marginLeft: "0.75rem", paddingLeft: `${row.depth * 0.5}rem` }
          : undefined;

    return (
        <div
            className={`flex items-center gap-1 rounded hover:bg-base-200 ${spacing} ${active ? "bg-base-300 font-semibold" : ""}`}
            style={indent}
            onClick={windowed ? undefined : () => onLeftClick(filter)}
            onContextMenu={(event) => onRightClick(event, { x: event.clientX, y: event.clientY, ...filter, label })}
        >
            {row.hasChildren ? (
                <button
                    type="button"
                    className={windowed ? "shrink-0 p-0.5" : "p-0.5 rounded hover:bg-base-300"}
                    aria-label={`${expanded ? "Collapse" : "Expand"} ${label}`}
                    aria-expanded={expanded}
                    onClick={(event) => {
                        event.stopPropagation();
                        toggleExpand(row.key);
                    }}
                >
                    {expanded ? <ChevronDown size={12} /> : <ChevronRight size={12} />}
                </button>
            ) : (
                <span className={windowed ? "w-4 shrink-0" : "w-3"} />
            )}
            <Icon
                size={12}
                className={`shrink-0 ${windowed ? "" : row.depth === 0 ? "text-primary" : "text-base-content/60"}`}
            />
            <button
                type="button"
                className="truncate font-mono text-left min-w-0 flex-1 focus-visible:outline focus-visible:outline-2 focus-visible:outline-primary"
                title={label}
                aria-pressed={active}
                onClick={windowed ? () => onLeftClick(filter) : undefined}
            >
                {row.label}
            </button>
            {(windowed || row.depth === 0 || row.count > 0) && (
                <span className={`badge badge-xs badge-ghost ${windowed ? "shrink-0" : "ml-auto"}`}>{row.count}</span>
            )}
        </div>
    );
}
