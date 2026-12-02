import { useQuery } from "@tanstack/react-query";
import { getCampaignVisualization, getCampaignTimeline } from "@/api/visualization";
import { queryKeys } from "./queries";

// REST provides restart-safe history and a polling fallback when SSE disconnects.
export function useCampaignVisualization(id: string, interval: number | false = false) {
    return useQuery({
        queryKey: queryKeys.campaigns.visualization(id),
        queryFn: ({ signal }) => getCampaignVisualization(id, signal),
        enabled: !!id,
        refetchInterval: interval,
    });
}
export function useCampaignTimeline(id: string, offset: number, interval: number | false = false) {
    return useQuery({
        queryKey: queryKeys.campaigns.timeline(id, offset),
        queryFn: ({ signal }) => getCampaignTimeline(id, offset, 50, signal),
        enabled: !!id,
        refetchInterval: interval,
    });
}
