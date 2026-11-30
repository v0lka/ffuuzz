import { useRef, useState } from "react";
import { Link } from "react-router-dom";
import type { Finding } from "@/types/api";
import { getFindingArtifact } from "@/api/findings";
import { assertCurrentAPIAccess, getAPIAccessRevision } from "@/api/access";
import { downloadBlob } from "@/utils/download";
import { CURLExportButton } from "./CURLExportButton";
import { ActionError } from "./ActionError";
import { isMLFinding, mlReproduction } from "@/utils/ml";
import { useModalDialog } from "@/hooks/useModalDialog";

export function FindingActionsDialog({
    finding,
    onClose,
    onReproduce,
    canReproduce,
    pending,
    reproductionError,
    returnTo,
}: {
    finding: Finding;
    onClose: () => void;
    onReproduce: () => void;
    canReproduce: boolean;
    pending: boolean;
    reproductionError?: Error | null;
    returnTo?: string;
}) {
    const dialog = useModalDialog();
    const flight = useRef(false);
    const [exporting, setExporting] = useState(false);
    const [error, setError] = useState<Error | null>(null);
    // Artifact export uses the same publication and integrity checks as the viewer.
    const download = async () => {
        if (flight.current) return;
        const startedAt = getAPIAccessRevision();
        flight.current = true;
        setExporting(true);
        setError(null);
        try {
            const artifact = await getFindingArtifact(finding.id);
            assertCurrentAPIAccess(startedAt);
            downloadBlob(
                new Blob([JSON.stringify(artifact, null, 2)], { type: "application/json" }),
                `finding-${finding.id}.json`,
            );
        } catch (cause) {
            setError(cause instanceof Error ? cause : new Error("Could not export artifact."));
        } finally {
            flight.current = false;
            setExporting(false);
        }
    };
    return (
        <dialog
            ref={dialog}
            className="modal ff-modal"
            aria-label="Finding actions"
            onCancel={(event) => {
                event.preventDefault();
                if (!exporting) onClose();
            }}
        >
            <div className="modal-box min-w-0 max-w-xl space-y-4">
                <header className="ff-modal-header">
                    <p className="ff-page-eyebrow">FINDING / ACTIONS</p>
                    <h2 className="font-bold text-lg">Finding actions</h2>
                    <p className="text-xs font-mono break-all opacity-70 mt-2">{finding.id}</p>
                </header>
                {isMLFinding(finding.type) && <p className="text-sm opacity-70">{mlReproduction}</p>}
                <div className="flex gap-2 flex-wrap">
                    {canReproduce && (
                        <button className="btn btn-sm" disabled={pending} onClick={onReproduce}>
                            {pending ? "Reproduction queued" : "Reproduce"}
                        </button>
                    )}
                    <Link
                        className="btn btn-sm"
                        to={`/findings/${finding.id}#artifact`}
                        state={returnTo ? { from: returnTo } : undefined}
                        onClick={onClose}
                    >
                        View Artifact
                    </Link>
                    <Link
                        className="btn btn-sm"
                        to={`/findings/${finding.id}#review`}
                        state={returnTo ? { from: returnTo } : undefined}
                        onClick={onClose}
                    >
                        Human review
                    </Link>
                    <button
                        className="btn btn-sm"
                        disabled={exporting}
                        onClick={() => {
                            void download();
                        }}
                    >
                        {exporting ? "Exporting…" : "Export"}
                    </button>
                </div>
                <p className="text-xs opacity-70">
                    Export downloads the verified JSON artifact, including captured request data. Artifact availability
                    is checked by the server.
                </p>
                <ActionError error={reproductionError} action="Reproduction failed" />
                <ActionError error={error} action="Artifact export failed" />
                <CURLExportButton kind="finding" id={finding.id} />
                <div className="modal-action">
                    <button className="btn" onClick={onClose} disabled={exporting}>
                        Done
                    </button>
                </div>
            </div>
            <button
                className="modal-backdrop"
                aria-label="Close finding actions"
                onClick={onClose}
                disabled={exporting}
            />
        </dialog>
    );
}
