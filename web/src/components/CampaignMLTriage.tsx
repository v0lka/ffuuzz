import { Link, useSearchParams } from "react-router-dom";
import { useMLTriageModel } from "@/hooks/mlTriage";
import { MLTriageModelDetails } from "./MLTriageModel";
import { MLTriageRunDetails } from "./MLTriageRun";
import { ActionError } from "./ActionError";

// Explicit saved URLs read historical receipts without listing, training or predicting.
export function CampaignMLTriage({ campaignId }: { campaignId: string }) {
    const [params] = useSearchParams();
    const modelId = params.get("ml_triage_model") || "",
        runId = params.get("ml_triage_run") || "";
    const selected = useMLTriageModel(modelId),
        model = selected.data?.campaign_id === campaignId ? selected.data : undefined;
    return (
        <section aria-label="Campaign ML triage" className="space-y-4 min-w-0">
            <h2 className="font-semibold">Saved ML triage</h2>
            <p role="status" className="text-sm opacity-70">
                ML triage is paused. These saved results are read-only; formal status and human reviews remain
                independent.
            </p>
            <Link className="link text-sm" to="/findings">
                All findings remain available
            </Link>
            <ActionError error={selected.error} action="Could not read saved ML triage model" />
            {modelId && selected.isLoading && <p role="status">Loading saved model summary…</p>}
            {selected.data && !model && <p role="alert">This model belongs to another campaign.</p>}
            {model && <MLTriageModelDetails model={model} />}
            {runId && <MLTriageRunDetails key={runId} id={runId} campaignId={campaignId} />}
            {!modelId && !runId && (
                <p className="text-sm">Open a saved model or run URL to read its historical results.</p>
            )}
        </section>
    );
}
