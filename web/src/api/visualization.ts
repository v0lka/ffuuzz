import { matching, readVisualization, readTimeline } from "./schemas";
import { API_BASE, get } from "./client";
import type { VisualizationResponse, TimelineResponse } from "@/types/visualization";

export function getCampaignVisualization(id: string, signal?: AbortSignal): Promise<VisualizationResponse> {
    return get(
        `${API_BASE}/campaigns/${encodeURIComponent(id)}/visualization`,
        undefined,
        signal,
        matching(readVisualization, "campaign_id", id),
    );
}
export function getCampaignTimeline(
    id: string,
    offset = 0,
    limit = 50,
    signal?: AbortSignal,
): Promise<TimelineResponse> {
    return get(
        `${API_BASE}/campaigns/${encodeURIComponent(id)}/timeline`,
        { limit, offset },
        signal,
        matching(readTimeline, "campaign_id", id),
    );
}
