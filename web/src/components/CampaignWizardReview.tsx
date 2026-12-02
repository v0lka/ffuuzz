import { Link } from "react-router-dom";
import type { CampaignConfig } from "@/types/api";
import { redactCampaignReview } from "@/utils/campaignConfig";
import { llmMutationLimits } from "@/utils/llmMutations";
import type { CampaignFormValues } from "./CampaignConfigForm";
import type { RecordingFieldsProps } from "./CampaignFields";
import { RecordingKindBadge } from "./RecordingPurpose";

export const steps = ["Recordings", "Target and limits", "Mutations", "Detectors", "Triage", "Review"];

export function CampaignReview({
    review,
    recordings,
    unclassifiedCount,
    onRetryRecordings,
    onEdit,
    locked,
}: {
    review: CampaignFormValues;
    recordings: RecordingFieldsProps["recordings"];
    unclassifiedCount: number;
    onRetryRecordings: RecordingFieldsProps["onRetryRecordings"];
    onEdit: (step: number) => void;
    locked: boolean;
}) {
    return (
        <section aria-label="Validated campaign review" className="space-y-4">
            <p role="status" className="text-success text-sm">
                Configuration validated and normalized by the server.
            </p>
            <div className="flex flex-wrap gap-2" role="group" aria-label="Edit reviewed campaign settings">
                {steps.slice(0, 5).map((label, index) => (
                    <button
                        type="button"
                        className="btn btn-outline btn-sm"
                        disabled={locked}
                        key={label}
                        onClick={() => onEdit(index)}
                    >
                        Edit {label.toLowerCase()}
                    </button>
                ))}
            </div>
            <div className="card bg-base-200 p-4 space-y-3 text-sm">
                <p>
                    Campaign name: <strong>{review.name}</strong>
                </p>
                <p className="break-all">
                    LLM provider profile:{" "}
                    <strong>
                        {review.config.llm_backend && review.config.llm_backend !== "default"
                            ? review.config.llm_backend
                            : "Global local-model settings (default)"}
                    </strong>
                </p>
                <p className="break-all">
                    Target: {String((redactCampaignReview(review.config) as CampaignConfig).target.base_url)}
                </p>
                <p>
                    Saved run inputs:{" "}
                    {review.config.reproducibility?.retain_inputs
                        ? `kept for ${review.config.reproducibility.retention_hours || 24} hours`
                        : "off"}
                </p>
                <dl aria-label="Reviewed resource limits" className="grid sm:grid-cols-2 gap-2">
                    <div>
                        <dt>Workers</dt>
                        <dd>{review.config.limits.workers}</dd>
                    </div>
                    <div>
                        <dt>RPS</dt>
                        <dd>{review.config.limits.rps}</dd>
                    </div>
                    <div>
                        <dt>Max tests</dt>
                        <dd>{review.config.limits.max_tests || "Unlimited"}</dd>
                    </div>
                    <div>
                        <dt>Duration</dt>
                        <dd>
                            {review.config.limits.duration_sec
                                ? `${review.config.limits.duration_sec} seconds`
                                : "Unlimited"}
                        </dd>
                    </div>
                    <div>
                        <dt>Request timeout</dt>
                        <dd>{review.config.limits.req_timeout_ms} ms</dd>
                    </div>
                </dl>
                <h3 className="font-semibold">Selected recordings ({review.recording_ids.length})</h3>
                <ul aria-label="Reviewed recordings" className="space-y-2 max-h-48 overflow-auto text-xs">
                    {review.recording_ids.map((id) => {
                        const recording = recordings.find((row) => row.id === id);
                        return (
                            <li key={id} className="space-x-2">
                                <Link
                                    className="link font-mono break-all"
                                    to={`/recordings/${encodeURIComponent(id)}`}
                                    target="_blank"
                                    rel="noreferrer"
                                >
                                    {id}
                                </Link>
                                {recording && <RecordingKindBadge kind={recording.kind} />}
                            </li>
                        );
                    })}
                </ul>
                {unclassifiedCount > 0 && (
                    <div role="alert" className="space-y-2">
                        <p>
                            Choose a purpose for {unclassifiedCount} selected recording(s) before using Create and
                            Start. You can create the campaign and classify its recordings afterwards.
                        </p>
                        {onRetryRecordings && (
                            <button type="button" className="btn btn-outline btn-xs" onClick={onRetryRecordings}>
                                Refresh recording purposes
                            </button>
                        )}
                    </div>
                )}
            </div>
            {/* Review makes model preparation visible before the explicit Create and Start action. */}
            {review.config.mutations.llm?.enabled && (
                <div aria-label="Reviewed LLM mutation settings" className="card bg-base-200 p-4 space-y-2 text-sm">
                    <h3 className="font-semibold">LLM mutations enabled</h3>
                    <p>
                        Starting prepares payloads once, before any target traffic. The campaign does not start if
                        preparation fails.
                    </p>
                    <dl className="grid sm:grid-cols-3 gap-3">
                        {llmMutationLimits.map((limit) => (
                            <div key={limit.key}>
                                <dt>{limit.label}</dt>
                                <dd>{review.config.mutations.llm?.[limit.key] || limit.defaultValue}</dd>
                            </div>
                        ))}
                    </dl>
                </div>
            )}
            <details className="border border-base-300 rounded-box p-3" open>
                <summary className="font-semibold text-sm cursor-pointer">Validated configuration</summary>
                <p className="text-xs opacity-70 my-2">
                    Secret values, custom payloads, regex and dictionary contents are hidden in this preview. The
                    complete validated configuration is sent when creating the campaign. Drafts stay in application
                    memory and are not saved in browser storage.
                </p>
                <pre
                    aria-label="Validated campaign configuration"
                    className="text-xs font-mono whitespace-pre-wrap break-all max-h-96 overflow-auto"
                >
                    {JSON.stringify(redactCampaignReview(review.config), null, 2)}
                </pre>
            </details>
        </section>
    );
}
