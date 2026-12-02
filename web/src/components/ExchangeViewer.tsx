import { useState } from "react";
import type { Exchange } from "@/types/api";
import { MethodBadge } from "@/components/StatusBadge";
import { HeadersTable } from "@/components/HeadersTable";
import { BodyViewer } from "@/components/BodyViewer";
import { Pagination } from "./Pagination";

interface ExchangeViewerProps {
    entries: Exchange[];
    entryOffset?: number;
}

export function ExchangeViewer({ entries, entryOffset = 0 }: ExchangeViewerProps) {
    const [expanded, setExpanded] = useState<Set<string>>(new Set());
    const [offset, setOffset] = useState(0);
    const pageSize = 20;
    const pageOffset = Math.min(offset, Math.max(0, Math.floor(((entries?.length ?? 0) - 1) / pageSize) * pageSize));

    const toggle = (idx: string) => {
        setExpanded((prev) => {
            const next = new Set(prev);
            if (next.has(idx)) next.delete(idx);
            else next.add(idx);
            return next;
        });
    };

    if (!entries || entries.length === 0) {
        return <p className="text-sm opacity-60">No entries available.</p>;
    }

    return (
        <div className="space-y-2">
            {/* Expanded payloads have variable height; pagination bounds their DOM without clipping. */}
            {entries.slice(pageOffset, pageOffset + pageSize).map((ex, index) => {
                // Original positions distinguish exchanges even when request IDs repeat.
                const position = entryOffset + pageOffset + index;
                const key = `${position}:${ex.request_id}`;
                return (
                    <div key={key} className="collapse collapse-arrow bg-base-200">
                        <input
                            type="checkbox"
                            aria-label={`Expand exchange ${position + 1}`}
                            checked={expanded.has(key)}
                            onChange={() => toggle(key)}
                        />
                        <div className="collapse-title flex flex-wrap items-center gap-3 text-sm min-w-0">
                            <span className="opacity-50 w-6">#{position + 1}</span>
                            <MethodBadge method={ex.request.method} />
                            <span className="font-mono min-w-0 break-all">
                                {ex.request.path}
                                {ex.request.query && <span className="opacity-70">?{ex.request.query}</span>}
                            </span>
                            <span
                                className={`badge badge-xs ${
                                    ex.response.status >= 400
                                        ? "badge-error"
                                        : ex.response.status >= 300
                                          ? "badge-warning"
                                          : "badge-success"
                                }`}
                            >
                                {ex.response.status}
                            </span>
                            <span className="opacity-50">{ex.duration_ms}ms</span>
                        </div>
                        {expanded.has(key) && (
                            <div className="collapse-content">
                                <div className="grid md:grid-cols-2 gap-4 pt-2">
                                    <div className="min-w-0 overflow-hidden">
                                        <h4 className="text-xs font-bold mb-2">Request Headers</h4>
                                        <HeadersTable headers={ex.request.headers} />
                                        <h4 className="text-xs font-bold mt-3 mb-2">Request Body</h4>
                                        <BodyViewer
                                            bodyB64={ex.request.body_b64}
                                            truncated={ex.request.body_truncated}
                                        />
                                    </div>
                                    <div className="min-w-0 overflow-hidden">
                                        <h4 className="text-xs font-bold mb-2">Response Headers</h4>
                                        <HeadersTable headers={ex.response.headers} />
                                        <h4 className="text-xs font-bold mt-3 mb-2">Response Body</h4>
                                        <BodyViewer
                                            bodyB64={ex.response.body_b64}
                                            truncated={ex.response.body_truncated}
                                        />
                                    </div>
                                </div>
                            </div>
                        )}
                    </div>
                );
            })}
            {entries.length > pageSize && (
                <>
                    <p className="text-xs opacity-70">
                        Entries {pageOffset + 1}–{Math.min(pageOffset + pageSize, entries.length)} of{" "}
                        {entries.length.toLocaleString()}.
                    </p>
                    <Pagination
                        offset={pageOffset}
                        limit={pageSize}
                        hasMore={pageOffset + pageSize < entries.length}
                        onPageChange={setOffset}
                    />
                </>
            )}
        </div>
    );
}
