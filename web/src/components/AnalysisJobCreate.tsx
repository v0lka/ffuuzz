import { useState } from "react";
import { useAnalysisJobSubmission } from "@/hooks/analysisJobs";
import { useCommandNavigation } from "@/hooks/useCommandNavigation";
import type { AnalysisJobInput, AnalysisJobMode } from "@/types/analysisJobs";
import { ActionError } from "./ActionError";

// Freeze the key and payload until a submission has a receipt or is explicitly discarded.
export function AnalysisJobCreate({
    campaignId,
    blocked,
    onCreated,
}: {
    campaignId: string;
    blocked: boolean;
    onCreated: (id: string) => void;
}) {
    const create = useAnalysisJobSubmission(campaignId);
    const captureNavigation = useCommandNavigation();
    const [mode, setMode] = useState<AnalysisJobMode>("missing");
    const [ids, setIds] = useState("");
    const [approved, setApproved] = useState(false);
    const [discardApproved, setDiscardApproved] = useState(false);
    const [validation, setValidation] = useState("");
    const { attempt } = create;
    const pending = attempt?.phase === "sending";
    const unknown = attempt?.phase === "unknown";
    const accepted = attempt?.phase === "accepted" ? attempt.jobId : undefined;
    const frozen = attempt?.phase === "sending" || attempt?.phase === "unknown" ? attempt.input : undefined;
    const locked = !!attempt;
    const open = (id: string) => {
        create.acknowledge(id);
        onCreated(id);
    };
    const discard = () => {
        if (frozen) {
            setMode(frozen.mode);
            setIds(frozen.finding_ids?.join("\n") ?? "");
            setApproved(false);
        }
        create.discard();
        setDiscardApproved(false);
    };
    async function submit() {
        if (accepted) {
            open(accepted);
            return;
        }
        if (pending || (!attempt && blocked)) return;
        let input: AnalysisJobInput | undefined;
        if (!attempt) {
            const findingIds = ids.trim() ? ids.trim().split(/[\s,]+/) : [];
            if (findingIds.length > 10_000) {
                setValidation("At most 10,000 findings are allowed. No IDs have been truncated.");
                return;
            }
            if (findingIds.some((id) => !/^[a-f\d]{8}-[a-f\d]{4}-[a-f\d]{4}-[a-f\d]{4}-[a-f\d]{12}$/i.test(id))) {
                setValidation("Each finding ID must be a UUID.");
                return;
            }
            if (new Set(findingIds.map((id) => id.toLowerCase())).size !== findingIds.length) {
                setValidation("Remove duplicate finding IDs before submitting.");
                return;
            }
            if (mode === "reanalyze" && !approved) return;
            input = { mode, ...(findingIds.length ? { finding_ids: findingIds } : {}) };
            setValidation("");
        }
        const canOpen = captureNavigation();
        setDiscardApproved(false);
        try {
            const id = await create.submit(input);
            if (id && canOpen()) open(id);
        } catch {
            /* Keep the exact request identity for a deliberate retry. */
        }
    }
    return (
        <section aria-label="New analysis job" className="border border-base-300 rounded-box p-3 space-y-3">
            <p className="text-sm">
                With no IDs, the job selects UNCONFIRMED findings. Explicit IDs select those findings in this campaign,
                including other formal statuses. Analysis uses the selected local model. A job can contain at most
                10,000 findings; larger selections are rejected.
            </p>
            <label className="form-control block">
                <span className="label-text">Analysis mode</span>
                <select
                    aria-label="Analysis mode"
                    className="select select-bordered w-full mt-1"
                    value={frozen?.mode ?? mode}
                    disabled={locked}
                    onChange={(event) => {
                        setMode(event.target.value as AnalysisJobMode);
                        setApproved(false);
                    }}
                >
                    <option value="missing">Missing assessments only</option>
                    <option value="reanalyze">Reanalyze selected findings</option>
                </select>
            </label>
            <label className="form-control block">
                <span className="label-text">Finding IDs (optional)</span>
                <textarea
                    aria-label="Finding IDs (optional)"
                    className="textarea textarea-bordered w-full font-mono text-xs mt-1"
                    value={frozen ? (frozen.finding_ids?.join("\n") ?? "") : ids}
                    disabled={locked}
                    onChange={(event) => setIds(event.target.value)}
                    placeholder="UUIDs separated by commas or whitespace; empty selects all eligible findings"
                />
            </label>
            {(frozen?.mode ?? mode) === "reanalyze" && (
                <label className="flex gap-2 items-start text-sm">
                    <input
                        type="checkbox"
                        className="checkbox checkbox-sm"
                        checked={approved || !!frozen}
                        disabled={locked}
                        onChange={(event) => setApproved(event.target.checked)}
                    />
                    I authorize new local model calls for findings with existing assessments.
                </label>
            )}
            {validation && (
                <p role="alert" className="text-sm text-error">
                    {validation}
                </p>
            )}
            <ActionError error={create.error} action="Could not obtain a job receipt" />
            {unknown && (
                <p role="status" className="text-sm text-warning">
                    This request may already have been accepted. Check saved jobs. Retrying this submission keeps the
                    same Idempotency-Key and payload.
                </p>
            )}
            <button
                type="button"
                className="btn btn-accent btn-sm"
                disabled={pending || (!attempt && (blocked || (mode === "reanalyze" && !approved)))}
                onClick={() => {
                    void submit();
                }}
            >
                {pending
                    ? "Submitting…"
                    : accepted
                      ? "Open accepted job"
                      : unknown
                        ? "Retry same submission"
                        : "Create analysis job"}
            </button>
            {unknown && (
                <div className="space-y-2">
                    <label className="flex gap-2 items-start text-sm">
                        <input
                            type="checkbox"
                            className="checkbox checkbox-sm"
                            checked={discardApproved}
                            onChange={(event) => setDiscardApproved(event.target.checked)}
                        />
                        I checked saved jobs and understand a new submission could repeat model calls.
                    </label>
                    <button
                        type="button"
                        className="btn btn-ghost btn-sm"
                        disabled={!discardApproved || blocked}
                        onClick={discard}
                    >
                        Discard submission identity and edit
                    </button>
                </div>
            )}
        </section>
    );
}
