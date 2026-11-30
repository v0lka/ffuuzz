import { useState } from "react";
import type { FindingAnalysisAttempt } from "@/types/assessment";
import { useFindingAnalysisInput } from "@/hooks/assessment";
import { downloadBlob } from "@/utils/download";
import { ActionError } from "./ActionError";
import { JsonViewer } from "./JsonViewer";

// The readable preview and byte-preserving export come from the saved attempt,
// never today's finding evidence or a new model request.
export function FindingAnalysisInput({ findingId, attempt }: { findingId: string; attempt: FindingAnalysisAttempt }) {
    const [open, setOpen] = useState(false),
        [downloadError, setDownloadError] = useState<Error | null>(null);
    const available = attempt.evidence_schema_version > 0 && /^[a-f0-9]{64}$/i.test(attempt.input_sha256);
    const query = useFindingAnalysisInput(findingId, attempt, open && available);
    const download = () => {
        if (!query.isSuccess || query.isFetching) return;
        setDownloadError(null);
        try {
            downloadBlob(
                new Blob([query.data.json], { type: "application/json" }),
                `ffuuzz-analysis-input-${attempt.id}.json`,
            );
        } catch (cause) {
            setDownloadError(
                cause instanceof Error ? cause : new Error("Could not download the saved analysis input."),
            );
        }
    };
    return (
        <section aria-label={`Saved input for analysis ${attempt.id}`} className="space-y-3 min-w-0">
            <div className="flex gap-2 flex-wrap">
                <button
                    type="button"
                    className="btn btn-outline btn-sm"
                    disabled={!available || query.isFetching}
                    onClick={() => {
                        setOpen(true);
                        setDownloadError(null);
                        if (open) void query.refetch();
                    }}
                >
                    {open ? "Reload saved input" : "View saved input"}
                </button>
                {open && (
                    <>
                        <button type="button" className="btn btn-ghost btn-sm" onClick={() => setOpen(false)}>
                            Hide saved input
                        </button>
                        <button
                            type="button"
                            className="btn btn-outline btn-sm"
                            disabled={!query.isSuccess || query.isFetching}
                            onClick={download}
                        >
                            Download saved input (JSON)
                        </button>
                    </>
                )}
            </div>
            {!available && (
                <p className="text-xs opacity-70">No reproducible input snapshot is recorded for this attempt.</p>
            )}
            {open && (
                <>
                    <p className="text-xs opacity-70">
                        Saved redacted evidence for this attempt. The preview is formatted for reading; the download
                        preserves the input JSON returned by the server. Loading it starts no model request.
                    </p>
                    {query.isFetching && (
                        <p role="status" className="text-sm">
                            Loading saved analysis input…
                        </p>
                    )}
                    <ActionError error={query.error} action="Could not load saved analysis input" />
                    <ActionError error={downloadError} action="Could not download saved analysis input" />
                    {query.isSuccess && (
                        <div className="min-w-0">
                            <JsonViewer data={query.data.input} />
                        </div>
                    )}
                </>
            )}
        </section>
    );
}
