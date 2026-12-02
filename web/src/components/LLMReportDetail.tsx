import { useRef } from "react";
import { useCancelLLMReport, useLLMReport } from "@/hooks/llmReports";
import { isActiveLLMReport, llmReportLabels } from "@/types/llmReports";
import { ActionError } from "./ActionError";
import { formatDateTime } from "./TimeAgo";

// A selected URL restores saved data. Cancellation requires its own user action.
export function LLMReportDetail({
    campaignId,
    id,
    visible = true,
}: {
    campaignId: string;
    id: string;
    visible?: boolean;
}) {
    const detail = useLLMReport(campaignId, id, visible),
        cancel = useCancelLLMReport(campaignId),
        flight = useRef(false);
    const report = detail.data;
    async function stop() {
        if (flight.current || !report || !isActiveLLMReport(report)) return;
        flight.current = true;
        try {
            await cancel.mutateAsync(id);
        } catch {
            /* The mutation error remains visible below. */
        } finally {
            flight.current = false;
        }
    }
    return (
        <section aria-label="Selected LLM report" className="rounded-box border border-base-300 p-4 space-y-3 min-w-0">
            <div className="flex justify-between items-center flex-wrap gap-2">
                <h3 className="font-semibold">{report ? llmReportLabels[report.status] : "Saved LLM report"}</h3>
                <div className="flex gap-2 flex-wrap">
                    <button
                        type="button"
                        className="btn btn-sm"
                        disabled={detail.isFetching}
                        onClick={() => {
                            void detail.refetch();
                        }}
                    >
                        Refresh selected report
                    </button>
                    {report && isActiveLLMReport(report) && (
                        <button
                            type="button"
                            className="btn btn-outline btn-sm"
                            disabled={cancel.isPending || !!detail.error || detail.isFetching}
                            onClick={() => {
                                void stop();
                            }}
                        >
                            {cancel.isPending ? "Cancelling report…" : "Cancel LLM report"}
                        </button>
                    )}
                </div>
            </div>
            <code className="block text-xs break-all">{id}</code>
            {detail.isLoading && <p role="status">Loading saved report…</p>}
            <ActionError error={detail.error} action="Could not read LLM report" />
            {cancel.error?.name === "AbortError" ? (
                <p role="alert" className="text-error">
                    Cancellation was not acknowledged.
                </p>
            ) : (
                <ActionError error={cancel.error} action="Could not cancel LLM report" />
            )}
            {cancel.error && (
                <p className="text-sm">
                    Refresh this report to check its saved status. Closing the page does not cancel generation.
                </p>
            )}
            {report && (
                <>
                    <p className="text-sm">
                        Advisory model output. Verify every claim against the original evidence. Formal findings and
                        deterministic exports remain unchanged.
                    </p>
                    <dl className="grid sm:grid-cols-2 gap-3 text-sm [&_dd]:break-all">
                        <div>
                            <dt className="opacity-60">Selected findings</dt>
                            <dd>{report.selected}</dd>
                        </div>
                        <div>
                            <dt className="opacity-60">Snapshot as of</dt>
                            <dd>{formatDateTime(report.source_as_of)}</dd>
                        </div>
                        <div>
                            <dt className="opacity-60">Created</dt>
                            <dd>{formatDateTime(report.created_at)}</dd>
                        </div>
                        <div>
                            <dt className="opacity-60">Updated</dt>
                            <dd>{formatDateTime(report.updated_at)}</dd>
                        </div>
                        <div>
                            <dt className="opacity-60">Deadline</dt>
                            <dd>{formatDateTime(report.deadline_at)}</dd>
                        </div>
                        {report.finished_at && (
                            <div>
                                <dt className="opacity-60">Finished</dt>
                                <dd>{formatDateTime(report.finished_at)}</dd>
                            </div>
                        )}
                        <div>
                            <dt className="opacity-60">Requested model</dt>
                            <dd>{report.model_requested}</dd>
                        </div>
                        {report.model_used && (
                            <div>
                                <dt className="opacity-60">Used model</dt>
                                <dd>{report.model_used}</dd>
                            </div>
                        )}
                        <div>
                            <dt className="opacity-60">Prompt version</dt>
                            <dd className="font-mono text-xs">{report.prompt_version}</dd>
                        </div>
                        <div>
                            <dt className="opacity-60">Input SHA-256</dt>
                            <dd className="font-mono text-xs">{report.input_sha256}</dd>
                        </div>
                    </dl>
                    {report.error_code && (
                        <p role="status" className="text-sm">
                            Report ended with code: <code>{report.error_code}</code>. No generation is retried
                            automatically.
                        </p>
                    )}
                    {report.outcome_unknown && (
                        <p role="status" className="text-sm text-warning">
                            Unknown provider outcome: the model call may have completed even though no reliable result
                            was saved. Cancellation or interruption does not prove the provider performed no work. No
                            generation is retried automatically.
                        </p>
                    )}
                    {isActiveLLMReport(report) && (
                        <p role="status" className="text-sm">
                            Generation is {report.status}. Status refreshes automatically while this report is active.
                            Leaving this page does not cancel it.
                        </p>
                    )}
                    {report.content !== undefined ? (
                        <section aria-label="Report text" className="space-y-2 min-w-0">
                            <h4 className="font-semibold text-sm">Model text · unverified advice</h4>
                            {/* Treat all model text as inert characters, including HTML, Markdown and URLs. */}
                            <pre className="whitespace-pre-wrap break-words [overflow-wrap:anywhere] font-sans text-sm bg-base-200 rounded-box p-4">
                                {report.content}
                            </pre>
                        </section>
                    ) : (
                        !isActiveLLMReport(report) && <p className="text-sm opacity-70">No report text was saved.</p>
                    )}
                </>
            )}
        </section>
    );
}
