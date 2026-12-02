import { useState } from "react";
import { useSearchParams } from "react-router-dom";
import { getAPIAccessRevision, useAPIAccessRevision } from "@/api/access";
import { useCreateLLMReport, useLLMReports } from "@/hooks/llmReports";
import { llmReportLabels } from "@/types/llmReports";
import { LLMReportCreate } from "./LLMReportCreate";
import { LLMReportDetail } from "./LLMReportDetail";
import { ActionError } from "./ActionError";
import { Pagination } from "./Pagination";
import { formatDateTime } from "./TimeAgo";

// History is readable without generation enabled; opening a tab performs GETs only.
export function CampaignLLMReports({ campaignId, visible = true }: { campaignId: string; visible?: boolean }) {
    const [params, setParams] = useSearchParams(),
        [offset, setOffset] = useState(0),
        [createOpen, setCreateOpen] = useState(false);
    const [checked, setChecked] = useState<{ key: string; delivery: number; revision: number }>();
    const revision = useAPIAccessRevision(),
        create = useCreateLLMReport(campaignId);
    const unknown = create.attempt?.phase === "unknown" ? create.attempt : undefined;
    const latest = useLLMReports(campaignId, 0, visible),
        history = useLLMReports(campaignId, offset, visible);
    const selected = params.get("llm_report") || latest.data?.[0]?.report_id || "";
    function select(id: string) {
        const next = new URLSearchParams(params);
        next.set("llm_report", id);
        setParams(next, { preventScrollReset: true });
    }
    function created(id: string) {
        select(id);
        create.acknowledge(id);
        setOffset(0);
        setCreateOpen(false);
    }
    async function refresh() {
        const first = await latest.refetch(),
            page = offset ? await history.refetch() : first;
        // A refresh authorizes a new request only for the delivery it observed.
        if (unknown && first.isSuccess && page.isSuccess && revision === getAPIAccessRevision())
            setChecked({ key: unknown.key, delivery: unknown.delivery, revision });
    }
    return (
        <section aria-label="Campaign LLM reports" className="space-y-4 min-w-0">
            <div className="flex justify-between items-center flex-wrap gap-2">
                <h2 className="font-semibold">LLM reports</h2>
                <div className="flex gap-2 flex-wrap">
                    <button
                        type="button"
                        className="btn btn-sm"
                        disabled={latest.isFetching || history.isFetching}
                        onClick={() => {
                            void refresh();
                        }}
                    >
                        Refresh saved reports
                    </button>
                    <button
                        type="button"
                        className="btn btn-primary btn-sm"
                        aria-expanded={createOpen}
                        onClick={() => setCreateOpen((value) => !value)}
                    >
                        {createOpen ? "Close report form" : "New LLM report"}
                    </button>
                </div>
            </div>
            <p className="text-sm">
                Generate separate advisory model text about a campaign. Opening this tab, reading saved reports and
                refreshing status never call the model. Use the campaign's Export report action for the deterministic
                report.
            </p>
            <div hidden={!createOpen}>
                <LLMReportCreate
                    create={create}
                    checkedHistory={
                        !!checked &&
                        checked.key === unknown?.key &&
                        checked.delivery === unknown.delivery &&
                        checked.revision === revision
                    }
                    onCreated={created}
                />
            </div>
            <section aria-label="Saved LLM reports" className="space-y-3">
                <h3 className="font-semibold text-sm">Saved reports</h3>
                {history.isLoading && <p role="status">Loading saved reports…</p>}
                <ActionError error={latest.error || history.error} action="Could not read saved reports" />
                {history.isSuccess && !history.data.length && (
                    <p role="status" className="text-sm">
                        No saved reports on this page.
                    </p>
                )}
                <ul className="space-y-2">
                    {history.data?.map((report) => (
                        <li key={report.report_id}>
                            <button
                                type="button"
                                aria-pressed={selected === report.report_id}
                                className={`w-full text-left border rounded-box p-3 space-y-1 ${selected === report.report_id ? "border-primary" : "border-base-300"}`}
                                onClick={() => select(report.report_id)}
                            >
                                <span className="block text-sm font-semibold">
                                    {llmReportLabels[report.status]} · {formatDateTime(report.created_at)}
                                </span>
                                <code className="block text-xs break-all">{report.report_id}</code>
                                <span className="block text-xs">
                                    {report.selected} findings · advisory
                                    {report.outcome_unknown ? " · unknown provider outcome" : ""}
                                </span>
                            </button>
                        </li>
                    ))}
                </ul>
                <Pagination
                    offset={offset}
                    limit={50}
                    hasMore={!history.error && history.data?.length === 50 && offset + 50 <= 1_000_000}
                    onPageChange={setOffset}
                />
            </section>
            {selected && <LLMReportDetail key={selected} campaignId={campaignId} id={selected} visible={visible} />}
        </section>
    );
}
