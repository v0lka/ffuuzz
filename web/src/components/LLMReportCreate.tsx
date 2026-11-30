import { useEffect, useRef, useState } from "react";
import { getAPIAccessRevision, useAPIAccessRevision } from "@/api/access";
import type { useCreateLLMReport } from "@/hooks/llmReports";
import { ActionError } from "./ActionError";

const uuid = /^[a-f\d]{8}-[a-f\d]{4}-[a-f\d]{4}-[a-f\d]{4}-[a-f\d]{12}$/i;

// Preserve the draft and uncertainty when the form is temporarily hidden.
export function LLMReportCreate({
    create,
    checkedHistory,
    onCreated,
}: {
    create: ReturnType<typeof useCreateLLMReport>;
    checkedHistory: boolean;
    onCreated: (id: string) => void;
}) {
    const originalIds =
        create.attempt?.phase === "unknown" || create.attempt?.phase === "sending"
            ? create.attempt.input.finding_ids
            : undefined;
    const [scope, setScope] = useState(originalIds?.length ? "selected" : "all"),
        [ids, setIds] = useState(originalIds?.join("\n") ?? "");
    const [validation, setValidation] = useState("");
    const [acknowledged, setAcknowledged] = useState<{ key: string; delivery: number; revision: number }>();
    const revision = useAPIAccessRevision();
    const flight = useRef(false),
        mounted = useRef(true);
    useEffect(() => {
        mounted.current = true;
        return () => {
            mounted.current = false;
        };
    }, []);
    const unknown = create.attempt?.phase === "unknown" ? create.attempt : undefined;
    const pending = create.attempt?.phase === "sending";
    const accepted = create.attempt?.phase === "accepted" ? create.attempt.reportId : undefined;
    const confirmed =
        !!acknowledged &&
        acknowledged.key === unknown?.key &&
        acknowledged.delivery === unknown.delivery &&
        acknowledged.revision === revision;
    const blocked = !!unknown && (!checkedHistory || !confirmed);

    // Validate the entire selection; never truncate, silently deduplicate or broaden it.
    async function submit(retry = false) {
        if (flight.current || pending || accepted || (!retry && blocked)) return;
        const selected = ids
            .trim()
            .split(/[\s,]+/)
            .filter(Boolean)
            .map((id) => id.toLowerCase());
        if (
            !retry &&
            scope === "selected" &&
            (!selected.length ||
                selected.length > 100 ||
                selected.some((id) => !uuid.test(id)) ||
                new Set(selected).size !== selected.length)
        ) {
            setValidation(
                "Enter 1–100 distinct finding UUIDs, separated by commas or whitespace. Every ID must belong to this campaign.",
            );
            return;
        }
        setValidation("");
        flight.current = true;
        setAcknowledged(undefined);
        try {
            const id = await create.submit(
                retry ? "retry" : scope === "all" ? {} : { finding_ids: selected },
                checkedHistory && confirmed ? acknowledged : undefined,
            );
            if (id && mounted.current && revision === getAPIAccessRevision()) onCreated(id);
        } catch {
            /* The mutation error remains visible below. */
        } finally {
            flight.current = false;
        }
    }
    return (
        <section aria-label="New LLM report" className="rounded-box border border-base-300 p-4 space-y-3 min-w-0">
            <h3 className="font-semibold">Generate an advisory report</h3>
            <p className="text-sm">
                This explicit action calls the selected local model using a fixed, redacted metadata snapshot. Raw HTTP
                traffic is excluded. The server accepts at most 100 findings and never silently samples a larger
                campaign.
            </p>
            <fieldset disabled={pending || blocked || !!accepted} className="space-y-3">
                <label className="block text-sm">
                    Report scope
                    <select
                        aria-label="Report scope"
                        className="select w-full mt-1"
                        value={scope}
                        onChange={(event) => setScope(event.target.value)}
                    >
                        <option value="all">All campaign findings (maximum 100)</option>
                        <option value="selected">Select finding IDs (1–100)</option>
                    </select>
                </label>
                {scope === "selected" && (
                    <label className="block text-sm">
                        Finding IDs
                        <textarea
                            aria-label="Finding IDs"
                            className="textarea w-full mt-1 font-mono"
                            rows={4}
                            value={ids}
                            onChange={(event) => setIds(event.target.value)}
                        />
                    </label>
                )}
            </fieldset>
            {validation && (
                <p role="alert" className="text-error text-sm">
                    {validation}
                </p>
            )}
            <ActionError error={create.error} action="Could not start LLM report" />
            {unknown && (
                <div role="status" className="space-y-2 text-sm">
                    <p>
                        The request outcome is unknown. A report may already exist. Refresh saved reports and inspect
                        the history before starting a new request. Another request uses a new key and may incur another
                        model call.
                    </p>
                    <button
                        type="button"
                        className="btn btn-sm"
                        onClick={() => {
                            void submit(true);
                        }}
                    >
                        Retry the same report request
                    </button>
                    <label className="flex items-start gap-2">
                        <input
                            type="checkbox"
                            className="checkbox checkbox-sm"
                            disabled={!checkedHistory}
                            checked={confirmed}
                            onChange={(event) =>
                                setAcknowledged(
                                    event.target.checked
                                        ? { key: unknown.key, delivery: unknown.delivery, revision }
                                        : undefined,
                                )
                            }
                        />
                        I checked saved reports and authorize a new model call
                    </label>
                </div>
            )}
            {accepted ? (
                <button type="button" className="btn btn-sm" onClick={() => onCreated(accepted)}>
                    Open accepted report
                </button>
            ) : (
                <button
                    type="button"
                    className="btn btn-primary btn-sm"
                    disabled={pending || blocked}
                    onClick={() => {
                        void submit();
                    }}
                >
                    {pending ? "Starting report…" : unknown ? "Start a new report request" : "Generate LLM report"}
                </button>
            )}
        </section>
    );
}
