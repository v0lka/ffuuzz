import {
    autopilotError,
    exportAutopilotReport,
    getAutopilotAttempt,
    getAutopilotManifest,
    getAutopilotReport,
} from "@/api/autopilot";
import { isObject } from "@/api/validation";
import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { Link } from "react-router-dom";

export function AutopilotAttemptView({ id, reference }: { id: string; reference: string }) {
    const attempt = useQuery({
        queryKey: ["autopilot", "attempt", id, reference],
        queryFn: ({ signal }) => getAutopilotAttempt(id, reference, signal),
        retry: false,
        refetchInterval: (query) =>
            query.state.data && ["reserved", "running", "unknown"].includes(query.state.data.state) ? 2000 : false,
        gcTime: 60000,
    });
    return (
        <section aria-label="Reproduction attempt" className="min-w-0 rounded-box border border-base-300 p-4 space-y-2">
            <h2 className="font-semibold">Reproduction attempt</h2>
            <p className="text-xs font-mono break-all">{reference}</p>
            {attempt.isPending && <p role="status">Loading saved attempt…</p>}
            {attempt.error && <p role="alert">{autopilotError(attempt.error).message}</p>}
            {attempt.data && (
                <>
                    <p role="status">
                        {attempt.data.state} · {attempt.data.result.verdict}
                    </p>
                    <p className="text-xs">
                        {attempt.data.result.completion_reason} · {attempt.data.result.completed_runs}/
                        {attempt.data.result.runs} comparisons · {attempt.data.result.matched_runs} matches ·{" "}
                        {attempt.data.result.healthy_controls} healthy controls
                    </p>
                    <p className="text-xs">{attempt.data.result.detector_reason}</p>
                    <Link className="link text-xs" to={`/findings/${encodeURIComponent(attempt.data.finding_ref)}`}>
                        View finding {attempt.data.finding_ref}
                    </Link>
                    <p className="text-xs font-mono break-all">Exact occurrence run: {attempt.data.run_ref}</p>
                </>
            )}
        </section>
    );
}

export function AutopilotReportView({ id, reference }: { id: string; reference: string }) {
    const [offset, setOffset] = useState(0),
        [exportError, setExportError] = useState("");
    const report = useQuery({
        queryKey: ["autopilot", "report", id, reference],
        queryFn: ({ signal }) => getAutopilotReport(id, reference, signal),
        retry: false,
        staleTime: Infinity,
        gcTime: 300000,
    });
    const manifest = useQuery({
        queryKey: ["autopilot", "manifest", id, reference, offset],
        queryFn: ({ signal }) => getAutopilotManifest(id, reference, offset, signal),
        retry: false,
        staleTime: Infinity,
        gcTime: 60000,
    });
    const recommendations = Array.isArray(report.data?.recommendations)
        ? report.data.recommendations
              .filter((item) => isObject(item) && typeof item.category === "string" && typeof item.comment === "string")
              .slice(0, 64)
        : [];
    return (
        <section aria-label="Task report" className="min-w-0 rounded-box border border-base-300 p-4 space-y-3">
            <h2 className="font-semibold text-lg">Task report</h2>
            <p className="font-mono text-xs break-all">Version: {reference}</p>
            {report.isPending && <p role="status">Loading immutable report…</p>}
            {report.error && <p role="alert">{autopilotError(report.error).message}</p>}
            {report.data && (
                <>
                    <p role="status" className="text-sm">
                        Reporting: {report.data.reporting_status}
                        {report.data.fallback ? " · factual fallback" : ""}
                    </p>
                    <p className="text-sm whitespace-pre-wrap break-words">{report.data.summary}</p>
                    <p className="text-xs">
                        {report.data.manifest_complete ? "Complete source manifest" : "Source manifest has gaps"}.{" "}
                        {report.data.completion_eligible
                            ? "Required work is eligible for completion."
                            : "Required work or inputs remain unresolved."}
                    </p>
                    {report.data.limitations.map((limitation, index) => (
                        <p className="text-xs text-warning whitespace-pre-wrap break-words" key={index}>
                            {limitation}
                        </p>
                    ))}
                    {recommendations.length > 0 && (
                        <ul className="space-y-2 text-sm">
                            {recommendations.map((item, index) => (
                                <li key={index} className="whitespace-pre-wrap break-words">
                                    <strong>{String(item.category)}</strong>: {String(item.comment)}
                                </li>
                            ))}
                        </ul>
                    )}
                    <button
                        className="btn btn-outline btn-sm"
                        onClick={() => {
                            setExportError("");
                            void exportAutopilotReport(id, reference).catch((error) =>
                                setExportError(autopilotError(error).message),
                            );
                        }}
                    >
                        Download report JSON
                    </button>
                    {exportError && <p role="alert">{exportError}</p>}
                </>
            )}
            {manifest.error && <p role="alert">{autopilotError(manifest.error).message}</p>}
            {manifest.data && (
                <>
                    <h3 className="font-semibold text-sm">Saved findings ({manifest.data.total})</h3>
                    <ul className="space-y-2 text-xs">
                        {manifest.data.findings.map((finding) => (
                            <li key={finding.finding_ref}>
                                <Link className="link" to={`/findings/${encodeURIComponent(finding.finding_ref)}`}>
                                    {finding.type} · {finding.severity || "unrated"} · {finding.finding_ref}
                                </Link>
                                <p className="opacity-70">
                                    {finding.status} · evidence {finding.evidence_state} · {finding.run_refs.length}{" "}
                                    occurrence run(s)
                                </p>
                            </li>
                        ))}
                    </ul>
                    <div className="flex gap-2">
                        <button
                            className="btn btn-xs"
                            disabled={offset === 0 || manifest.isFetching}
                            onClick={() => setOffset((previous) => Math.max(0, previous - 50))}
                        >
                            Previous findings
                        </button>
                        <button
                            className="btn btn-xs"
                            disabled={
                                offset + manifest.data.findings.length >= manifest.data.total || manifest.isFetching
                            }
                            onClick={() => setOffset((previous) => previous + 50)}
                        >
                            Next findings
                        </button>
                    </div>
                </>
            )}
        </section>
    );
}
