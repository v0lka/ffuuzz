import { useSearchParams } from "react-router-dom";
import { ResponseClusterDetail } from "./ResponseClusterDetail";

// Historical deep links never list campaigns or admit new clustering work.
export function CampaignResponseClusters({ campaignId }: { campaignId: string }) {
    const [params] = useSearchParams();
    const selected = params.get("response_cluster") || "";
    return (
        <section aria-label="Campaign response clustering" className="space-y-4 min-w-0">
            <h2 className="font-semibold">Saved response clusters</h2>
            <p role="status" className="text-sm opacity-70">
                Offline response clustering is paused. Only the explicitly selected saved result is shown.
            </p>
            <p className="text-xs opacity-70">
                Rarity inside this cohort does not prove a vulnerability. LLM configuration, providers and HTTP replay
                are not used to read saved results.
            </p>
            {selected ? (
                <ResponseClusterDetail key={selected} id={selected} campaignId={campaignId} />
            ) : (
                <p className="text-sm">Open a saved cluster run URL to read its historical result.</p>
            )}
        </section>
    );
}
