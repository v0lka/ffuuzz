import { useState } from "react";
import { useModalDialog } from "@/hooks/useModalDialog";
import type { CampaignRun } from "@/types/control-api.generated";
import type { CampaignStatus } from "@/types/api";
import { ApiClientError } from "@/api/client";
import { useDeleteCampaignRunInputs, useRunInputAvailability } from "@/hooks/campaignRuns";
import { campaignCommandErrorMessage, useCampaignCommand } from "@/hooks/campaignCommands";
import { CampaignCommandStatus } from "./CampaignCommandStatus";
import { ActionError } from "./ActionError";
import { ConfirmDialog } from "./ConfirmDialog";
import { formatDateTime } from "./TimeAgo";

const inputLabels = {
    available: "Saved inputs available",
    expired: "Saved inputs expired",
    unavailable: "Saved inputs unavailable",
};
export function RunInputAvailability({ run }: { run: CampaignRun }) {
    const state = useRunInputAvailability(run);
    return <span className="badge badge-outline badge-sm">{inputLabels[state]}</span>;
}

// Repeat commands retain only their source identity and operation receipt in browser storage.
export function CampaignRunInputs({
    run,
    campaignStatus,
    onAction,
}: {
    run: CampaignRun;
    campaignStatus: CampaignStatus;
    onAction?: () => void;
}) {
    const availability = useRunInputAvailability(run);
    const repeat = useCampaignCommand("repeat", run.campaign_id, run.id);
    const deletion = useDeleteCampaignRunInputs(run.campaign_id, run.id);
    const [confirm, setConfirm] = useState<"repeat" | "delete" | null>(null);
    const repeatDialog = useModalDialog(confirm === "repeat");
    const active = campaignStatus === "STARTING" || campaignStatus === "RUNNING" || campaignStatus === "STOPPING";
    const unknownAcceptance = repeat.isUnresolved && !(repeat.error instanceof ApiClientError && !repeat.receipt);
    const busy = unknownAcceptance || repeat.isPending || deletion.isPending;
    const unavailable =
        (repeat.error instanceof ApiClientError && repeat.error.code === "RUN_INPUTS_UNAVAILABLE") ||
        repeat.receipt?.error_code === "RUN_INPUTS_UNAVAILABLE";
    const canRepeat = availability === "available" && !unavailable && !active && !busy;
    const deletionError = deletion.error
        ? new Error(
              deletion.error instanceof ApiClientError
                  ? campaignCommandErrorMessage(deletion.error.code)
                  : "Input deletion could not be confirmed. Refresh this run and try again.",
          )
        : null;
    return (
        <section aria-label="Saved inputs for this run" className="border border-base-300 rounded-box p-3 space-y-3">
            <RunInputAvailability run={run} />
            {run.inputs_expire_at && (
                <p className="text-sm">
                    {availability === "expired" ? "Expired" : "Expiry time"}: {formatDateTime(run.inputs_expire_at)}
                </p>
            )}
            <p className="text-sm opacity-70">
                A repeat uses this run's saved inputs, configuration, seed and prepared mutation plan. Current campaign
                settings stay unchanged. Mutation planning does not call the LLM again. Results may differ because the
                live target and concurrent request timing can change.
            </p>
            {active && <p className="text-sm">Wait for the active campaign to stop before repeating a saved run.</p>}
            <div className="flex flex-wrap gap-2">
                <button
                    type="button"
                    className="btn btn-sm btn-primary"
                    disabled={!canRepeat}
                    onClick={() => {
                        onAction?.();
                        setConfirm("repeat");
                    }}
                >
                    Repeat saved run
                </button>
                <button
                    type="button"
                    className="btn btn-sm btn-outline btn-error"
                    disabled={busy || (!run.inputs_retained && !run.inputs_expire_at)}
                    onClick={() => {
                        onAction?.();
                        setConfirm("delete");
                    }}
                >
                    {deletion.isPending ? "Deleting saved inputs…" : "Delete saved inputs"}
                </button>
            </div>
            {deletion.isSuccess && (
                <p role="status" className="text-sm">
                    Saved inputs deleted. The run history remains available.
                </p>
            )}
            <ActionError error={deletionError} action="Could not delete saved inputs" />
            <CampaignCommandStatus action="Repeat" command={repeat} campaignId={run.campaign_id} />
            {confirm === "delete" && (
                <ConfirmDialog
                    title="Delete saved inputs"
                    message="Delete the sensitive input snapshot for this run? Its history and counters remain available, but repeating it will no longer be possible. An already running campaign continues."
                    confirmLabel="Delete input snapshot"
                    onCancel={() => setConfirm(null)}
                    onConfirm={() => {
                        setConfirm(null);
                        if (!busy) deletion.mutate();
                    }}
                />
            )}
            {confirm === "repeat" && (
                <dialog
                    ref={repeatDialog}
                    className="modal ff-modal"
                    aria-labelledby="repeat-run-title"
                    onCancel={(event) => {
                        event.preventDefault();
                        setConfirm(null);
                    }}
                >
                    <div className="modal-box space-y-4">
                        <header className="ff-modal-header">
                            <p className="ff-page-eyebrow">CAMPAIGN / SAVED RUN</p>
                            <h2 id="repeat-run-title" className="font-semibold text-lg">
                                Repeat saved run
                            </h2>
                        </header>
                        <p className="text-sm">
                            Repeats requests to the original target with the saved cookies and tokens. Current campaign
                            settings are not used.
                        </p>
                        <p className="text-sm">
                            This repeat uses the installed build. A different build can change mutation and detection
                            results even with identical saved inputs.{" "}
                            {run.build?.source_sha256
                                ? `Saved build: ${run.build.source_sha256}.`
                                : "The saved build identity is unknown."}
                        </p>
                        {availability !== "available" && (
                            <p role="status">These saved inputs are no longer available.</p>
                        )}
                        <div className="modal-action">
                            <button type="button" className="btn" onClick={() => setConfirm(null)}>
                                Cancel
                            </button>
                            <button
                                type="button"
                                className="btn btn-primary"
                                disabled={!canRepeat}
                                onClick={() => {
                                    if (!canRepeat) return;
                                    setConfirm(null);
                                    repeat.mutate(run.campaign_id);
                                }}
                            >
                                Repeat saved run
                            </button>
                        </div>
                    </div>
                </dialog>
            )}
        </section>
    );
}
