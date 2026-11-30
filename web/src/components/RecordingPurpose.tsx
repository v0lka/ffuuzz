import { useEffect, useState } from "react";
import { Link } from "react-router-dom";
import { ApiClientError } from "@/api/client";
import { useSetRecordingKind } from "@/hooks/queries";
import type { AssignableRecordingKind, RecordingKind, RecordingSession } from "@/types/api";
import {
    recordingKindDescriptions,
    recordingKindErrorId,
    recordingKindLabels,
    recordingSourceLabels,
} from "@/utils/recordingPurpose";
import { ActionError } from "./ActionError";

export function RecordingKindBadge({ kind }: { kind: RecordingKind }) {
    return (
        <span
            className={`badge badge-sm h-auto min-h-5 whitespace-normal py-0.5 ${kind === "unclassified" ? "badge-warning" : "badge-outline"}`}
            title={recordingKindDescriptions[kind]}
        >
            {recordingKindLabels[kind]}
        </span>
    );
}

// Older ambiguous sessions stay unselected until the user deliberately chooses.
export function RecordingPurpose({ recording }: { recording: RecordingSession }) {
    const update = useSetRecordingKind();
    const [choice, setChoice] = useState<AssignableRecordingKind | "">(
        recording.kind === "unclassified" ? "" : recording.kind,
    );
    useEffect(() => {
        setChoice(recording.kind === "unclassified" ? "" : recording.kind);
    }, [recording.id, recording.kind]);
    return (
        <section aria-label="Recording purpose" className="card bg-base-200">
            <div className="card-body p-4 space-y-3">
                <div className="flex flex-wrap gap-2 items-center">
                    <h2 className="font-semibold">Replay purpose</h2>
                    <RecordingKindBadge kind={recording.kind} />
                </div>
                <p className="text-sm">Source: {recordingSourceLabels[recording.source]}</p>
                {recording.kind === "unclassified" && (
                    <p role="alert" className="text-sm text-warning">
                        {recordingKindDescriptions.unclassified} Existing requests are kept.
                    </p>
                )}
                <form
                    onSubmit={(event) => {
                        event.preventDefault();
                        if (choice && choice !== recording.kind && !update.isPending)
                            update.mutate({ id: recording.id, kind: choice });
                    }}
                >
                    <fieldset className="space-y-3" disabled={update.isPending}>
                        <legend className="sr-only">Choose replay purpose</legend>
                        {(["independent", "scenario"] as const).map((kind) => (
                            <label key={kind} className="flex items-start gap-2 cursor-pointer">
                                <input
                                    type="radio"
                                    name={`purpose-${recording.id}`}
                                    className="radio radio-sm mt-1"
                                    checked={choice === kind}
                                    onChange={() => {
                                        setChoice(kind);
                                        update.reset();
                                    }}
                                />
                                <span className="text-sm">
                                    <strong>{recordingKindLabels[kind]}</strong>
                                    <span className="block text-xs opacity-70">{recordingKindDescriptions[kind]}</span>
                                </span>
                            </label>
                        ))}
                        <p className="text-xs opacity-70">
                            Saving changes how future campaign starts use this recording. Its source and stored requests
                            stay the same.
                        </p>
                        <button
                            className="btn btn-primary btn-sm"
                            type="submit"
                            disabled={!choice || choice === recording.kind || update.isPending}
                        >
                            {update.isPending ? "Saving purpose…" : "Save purpose"}
                        </button>
                    </fieldset>
                </form>
                <ActionError error={update.error} action="Could not save recording purpose" />
                {update.isSuccess && (
                    <p role="status" className="text-sm text-success">
                        Recording purpose saved.
                    </p>
                )}
            </div>
        </section>
    );
}

// Durable receipts expose a code; immediate validation errors can also identify a seed.
export function RecordingKindRequiredNotice({ campaignId, error }: { campaignId?: string; error?: Error | null }) {
    const id =
        error instanceof ApiClientError && error.code === "RECORDING_KIND_REQUIRED"
            ? recordingKindErrorId(error.message)
            : undefined;
    return (
        <div className="space-y-2 text-sm">
            <p>
                Choose a replay purpose for older recordings before starting this campaign. Save each choice, then
                explicitly start the campaign again.
            </p>
            {id && (
                <p>
                    <Link
                        className="link link-primary break-all"
                        to={`/recordings/${id}`}
                        target="_blank"
                        rel="noreferrer"
                    >
                        Choose purpose for recording {id}
                    </Link>
                </p>
            )}
            <Link
                className="link link-primary"
                to={campaignId ? `/campaigns/${encodeURIComponent(campaignId)}/edit` : "/recordings"}
                target="_blank"
                rel="noreferrer"
            >
                {campaignId ? "Review selected recordings" : "Review recordings"}
            </Link>
        </div>
    );
}
