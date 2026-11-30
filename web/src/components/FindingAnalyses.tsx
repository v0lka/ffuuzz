import { useEffect, useRef, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import type { LLMAnalysis } from "@/types/api";
import { useFindingAnalyses, useFindingAnalysisAttempt } from "@/hooks/assessment";
import { queryKeys, useAnalyzeFinding } from "@/hooks/queries";
import { ActionError } from "./ActionError";
import { LLMAssessment } from "./LLMAssessment";
import { FindingAnalysisInput } from "./FindingAnalysisInput";
import { formatDateTime } from "./TimeAgo";

// Reloads read attempt history only; a new model call always requires a separate click.
export function FindingAnalyses({
    findingId,
    latest,
    selectedId = "",
    visible = true,
}: {
    findingId: string;
    latest?: LLMAnalysis;
    selectedId?: string;
    visible?: boolean;
}) {
    const [open, setOpen] = useState(!!selectedId);
    const analyze = useAnalyzeFinding();
    const history = useFindingAnalyses(findingId, open && visible, analyze.isPending);
    const flight = useRef(false);
    const selected = useFindingAnalysisAttempt(findingId, selectedId, visible);
    const scrolled = useRef("");
    const historyRows = history.data?.pages.flat() ?? [];
    const rows = selected.data ? [selected.data, ...historyRows.filter((row) => row.id !== selectedId)] : historyRows;
    const running = rows.some((row) => row.status === "running");
    useEffect(() => {
        if (selectedId) setOpen(true);
    }, [selectedId]);
    useEffect(() => {
        if (
            visible &&
            selectedId &&
            open &&
            rows.some((row) => row.id === selectedId) &&
            scrolled.current !== selectedId
        ) {
            document.getElementById(`analysis-${selectedId}`)?.scrollIntoView?.({ block: "start" });
            scrolled.current = selectedId;
        }
    }, [selectedId, open, rows, visible]);
    const qc = useQueryClient();
    const observedRunning = useRef(false);
    // A run started elsewhere may finish while this page is open; refresh the latest saved result.
    useEffect(() => {
        if (running) {
            observedRunning.current = true;
            return;
        }
        if (observedRunning.current && history.isSuccess) {
            observedRunning.current = false;
            void qc.invalidateQueries({ queryKey: queryKeys.findings.detail(findingId) });
        }
    }, [findingId, running, history.isSuccess, qc]);
    return (
        <section aria-label="Advisory LLM assessments" className="card bg-base-200 min-w-0">
            <div className="card-body p-4 space-y-4 min-w-0">
                <h2 className="font-semibold">Advisory LLM assessments</h2>
                <p className="text-sm opacity-70">
                    New analysis attempts use the selected local model. Configuration changes apply after restart. A
                    failed attempt leaves previous successful assessments available. Requests rejected before analysis
                    starts may have no attempt record.
                </p>
                {latest && (
                    <section aria-label="Latest saved model assessment" className="space-y-3 min-w-0">
                        <h3 className="font-semibold text-sm">Latest saved model assessment</h3>
                        <LLMAssessment analysis={latest} />
                    </section>
                )}
                <div className="flex gap-2 flex-wrap">
                    <button
                        type="button"
                        className="btn btn-accent btn-sm"
                        disabled={analyze.isPending || running}
                        onClick={() => {
                            if (flight.current || analyze.isPending || running) return;
                            flight.current = true;
                            setOpen(true);
                            analyze.mutate(findingId, {
                                onSettled: () => {
                                    flight.current = false;
                                },
                            });
                        }}
                    >
                        {analyze.isPending
                            ? "Analysis pending…"
                            : latest
                              ? "Reanalyze with configured LLM"
                              : "Analyze with configured LLM"}
                    </button>
                    <button
                        type="button"
                        className="btn btn-sm"
                        disabled={open && history.isFetching}
                        onClick={() => {
                            if (open) void history.refetch();
                            else setOpen(true);
                        }}
                    >
                        {open ? "Refresh analysis history" : "Load analysis history"}
                    </button>
                </div>
                <p className="text-xs opacity-70">
                    Analysis may contact the configured model. Loading history starts no model request. A model name may
                    be a mutable tag; an immutable model revision is not guaranteed.
                </p>
                <ActionError
                    error={analyze.error}
                    action="Analysis failed; check saved attempt history before retrying"
                />
                {open && (
                    <>
                        <h3 className="font-semibold text-sm">Analysis attempt history</h3>
                        {history.isLoading && <p role="status">Loading analysis history…</p>}
                        <ActionError error={history.error} action="Could not load analysis history; polling paused" />
                        {selectedId && (
                            <div className="text-sm space-y-2">
                                <p className="break-all">
                                    Selected analysis: <code>{selectedId}</code>
                                </p>
                                {selected.isLoading && <p role="status">Loading selected attempt…</p>}
                                <ActionError
                                    error={selected.error}
                                    action="Could not read selected attempt; automatic updates paused"
                                />
                                {selected.error && (
                                    <button
                                        className="btn btn-sm"
                                        disabled={selected.isFetching}
                                        onClick={() => {
                                            void selected.refetch();
                                        }}
                                    >
                                        Refresh selected attempt
                                    </button>
                                )}
                            </div>
                        )}
                        {running && (
                            <p role="status" className="text-sm">
                                A saved attempt is running. Reading its status does not resubmit analysis.
                            </p>
                        )}
                        {history.isSuccess && !rows.length && (
                            <p role="status" className="text-sm">
                                No analysis attempts recorded. A legacy saved assessment may have no historical receipt.
                            </p>
                        )}
                        {rows.map((row) => (
                            <article
                                id={`analysis-${row.id}`}
                                key={row.id}
                                aria-label={`Analysis attempt ${row.id}`}
                                className={`border rounded-box p-3 space-y-3 min-w-0 ${row.id === selectedId ? "border-primary ring-1 ring-primary" : "border-base-300"}`}
                            >
                                <div className="flex gap-2 flex-wrap items-center">
                                    <h4 className="font-semibold text-sm">{row.status}</h4>
                                    <span className="font-mono text-xs break-all">{row.id}</span>
                                </div>
                                {row.evidence_schema_version === 0 && !row.input_sha256 && (
                                    <p className="text-xs text-warning">
                                        Legacy assessment: original input and evidence version are unknown. The recorded
                                        timestamp may come from the finding's migration metadata.
                                    </p>
                                )}
                                <dl className="text-xs space-y-1">
                                    <div>
                                        <dt className="inline opacity-70">
                                            {row.evidence_schema_version === 0 && !row.input_sha256
                                                ? "Recorded timestamp: "
                                                : "Started: "}
                                        </dt>
                                        <dd className="inline">{formatDateTime(row.started_at)}</dd>
                                    </div>
                                    <div>
                                        <dt className="inline opacity-70">Completed: </dt>
                                        <dd className="inline">
                                            {row.completed_at
                                                ? formatDateTime(row.completed_at)
                                                : "No terminal timestamp recorded"}
                                        </dd>
                                    </div>
                                    <div className="break-all">
                                        <dt className="inline opacity-70">Requested model: </dt>
                                        <dd className="inline">{row.model_requested || "Not recorded"}</dd>
                                    </div>
                                    <div className="break-all">
                                        <dt className="inline opacity-70">Reported model: </dt>
                                        <dd className="inline">{row.model_used || "Not recorded"}</dd>
                                    </div>
                                    <div>
                                        <dt className="inline opacity-70">Evidence schema: </dt>
                                        <dd className="inline">{row.evidence_schema_version || "Unknown (legacy)"}</dd>
                                    </div>
                                    <div className="break-all">
                                        <dt className="inline opacity-70">Prompt version: </dt>
                                        <dd className="inline">{row.prompt_version || "Not recorded"}</dd>
                                    </div>
                                    <div className="break-all">
                                        <dt className="inline opacity-70">Input SHA-256: </dt>
                                        <dd className="inline font-mono">{row.input_sha256 || "Not recorded"}</dd>
                                    </div>
                                </dl>
                                {row.error_code && (
                                    <p role="status" className="text-sm text-warning">
                                        Attempt error: {row.error_code}
                                    </p>
                                )}
                                {/* Bind historical advice to its own receipt, never to today's finding evidence. */}
                                {row.analysis && (
                                    <details className="min-w-0">
                                        <summary className="cursor-pointer text-sm font-semibold">
                                            View saved assessment
                                        </summary>
                                        <div className="pt-3">
                                            <LLMAssessment analysis={row.analysis} attempt={row} />
                                        </div>
                                    </details>
                                )}
                                {visible && <FindingAnalysisInput findingId={findingId} attempt={row} />}
                            </article>
                        ))}
                        {history.hasNextPage && (
                            <button
                                type="button"
                                className="btn btn-sm self-start"
                                disabled={history.isFetchingNextPage}
                                onClick={() => {
                                    void history.fetchNextPage();
                                }}
                            >
                                Load older analyses
                            </button>
                        )}
                    </>
                )}
            </div>
        </section>
    );
}
