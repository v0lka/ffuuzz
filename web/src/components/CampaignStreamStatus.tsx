import type { CampaignStreamPhase } from "@/hooks/useSSE";

interface Props {
    phase: CampaignStreamPhase;
    retryAt: number | null;
    onRetry: () => void;
}

// Connection recovery changes observation only; campaign controls remain server-confirmed.
export function CampaignStreamStatus({ phase, retryAt, onRetry }: Props) {
    if (phase === "live" || phase === "idle" || phase === "complete") return null;
    const messages: Partial<Record<CampaignStreamPhase, string>> = {
        connecting: "Connecting live updates. Saved results remain visible while regular reads keep the page current.",
        waiting: "Live updates interrupted. Reconnecting automatically; regular reads keep the page current.",
        offline:
            "You are offline. Live updates resume when your connection returns. Displayed results may be out of date.",
        "auth-required":
            "Live updates need API access. Enter your access token above to reconnect. Displayed results may be out of date.",
    };
    return (
        <section
            aria-label="Live update connection"
            className="rounded-box border border-base-300 p-3 text-sm space-y-2"
        >
            <p role="status">{messages[phase]}</p>
            {phase === "waiting" && retryAt && (
                <p className="text-xs opacity-70">
                    Next automatic retry:{" "}
                    <time dateTime={new Date(retryAt).toISOString()}>{new Date(retryAt).toLocaleTimeString()}</time>.
                </p>
            )}
            <button
                type="button"
                className="btn btn-sm"
                disabled={phase === "connecting" || phase === "offline" || phase === "auth-required"}
                onClick={onRetry}
            >
                Retry live updates
            </button>
        </section>
    );
}
