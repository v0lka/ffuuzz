import { CampaignStatusBadge } from "@/components/StatusBadge";
import type { useRenameCampaign } from "@/hooks/useRenameCampaign";
import type { Campaign } from "@/types/api";
import { Wifi, WifiOff } from "lucide-react";
import type { ReactNode } from "react";
export function CampaignHeader({
    c,
    rename,
    sseEnabled,
    isConnected,
    children,
}: {
    c: Campaign | undefined;
    rename: Pick<ReturnType<typeof useRenameCampaign>, "isPending">;
    sseEnabled: boolean;
    isConnected: boolean;
    children: ReactNode;
}) {
    return (
        <header className={c ? "ff-page-header" : undefined} hidden={!c}>
            {c && (
                <div className="min-w-0">
                    <p className="ff-page-eyebrow">02 / CAMPAIGN · HTTP</p>
                    <h1 className="text-2xl font-bold break-all">{c.name}</h1>
                    {rename.isPending && (
                        <p role="status" className="text-xs opacity-70">
                            Saving campaign name…
                        </p>
                    )}
                    <div className="flex items-center gap-2 mt-1">
                        <CampaignStatusBadge status={c.status} />
                        {sseEnabled && (
                            <span className="flex items-center gap-1 text-xs opacity-60">
                                {isConnected ? (
                                    <>
                                        <Wifi size={12} className="text-success" />
                                        Live
                                    </>
                                ) : (
                                    <>
                                        <WifiOff size={12} className="text-warning" />
                                        Reconnecting
                                    </>
                                )}
                            </span>
                        )}
                    </div>
                </div>
            )}
            <div className="ff-page-actions">{children}</div>
        </header>
    );
}
