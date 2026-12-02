import {
    campaign,
    finding,
    matching,
    readCampaign,
    readCampaignConfig,
    readCampaignConfigSnapshot,
    readCampaignStats,
} from "./schemas";
import { listDecoder } from "./validation";
import type {
    Campaign,
    CampaignConfig,
    CampaignConfigSnapshot,
    CampaignStats,
    CreateCampaignRequest,
    UpdateCampaignRequest,
    Finding,
    FindingListParams,
    AddRecordingsResponse,
} from "@/types/api";
import { resourceID, get, post, API_BASE } from "./client";
import { submitCampaignCommand } from "./campaignCommands";
import { readAddedRecordings } from "./mutationSchemas";
import { submitCampaignCreation } from "./campaignCreation";

export async function listCampaigns(
    params?: {
        status?: string;
        limit?: number;
        offset?: number;
    },
    signal?: AbortSignal,
): Promise<Campaign[]> {
    const result = await get<Campaign[]>(
        `${API_BASE}/campaigns`,
        params,
        signal,
        listDecoder<Campaign>("campaign list", campaign),
    );
    return result ?? [];
}

export function getCampaign(id: string, signal?: AbortSignal): Promise<Campaign> {
    return get<Campaign>(
        `${API_BASE}/campaigns/${resourceID(id)}`,
        undefined,
        signal,
        matching(readCampaign, "id", id),
    );
}

export function getCampaignConfig(id: string, signal?: AbortSignal): Promise<CampaignConfigSnapshot> {
    return get(`${API_BASE}/campaigns/${resourceID(id)}/config`, undefined, signal, readCampaignConfigSnapshot);
}

// The draft endpoint returns the configuration after server normalization.
export function validateCampaignConfig(config: CampaignConfig, signal?: AbortSignal): Promise<CampaignConfig> {
    return post(`${API_BASE}/campaigns/validate`, config, readCampaignConfig, signal);
}

export function getCampaignStats(id: string, signal?: AbortSignal): Promise<CampaignStats> {
    return get<CampaignStats>(
        `${API_BASE}/campaigns/${resourceID(id)}/stats`,
        undefined,
        signal,
        matching(readCampaignStats, "campaign_id", id),
    );
}

export async function getCampaignFindings(
    id: string,
    params?: Omit<FindingListParams, "campaign_id">,
    signal?: AbortSignal,
): Promise<Finding[]> {
    const result = await get<Finding[]>(
        `${API_BASE}/campaigns/${resourceID(id)}/findings`,
        params,
        signal,
        listDecoder<Finding>("campaign findings", finding),
    );
    return result ?? [];
}

export function createCampaign(req: CreateCampaignRequest, key: string, signal?: AbortSignal) {
    return submitCampaignCreation("create_campaign", key, JSON.stringify(req), signal);
}

export const startCampaign = (id: string, key: string, signal?: AbortSignal) =>
    submitCampaignCommand(id, "start", key, undefined, signal);
// Stop has no request key; its explicit run ID remains stable across retries.
export const stopCampaign = (id: string, runId: string, signal?: AbortSignal) =>
    submitCampaignCommand(id, "stop", undefined, runId, signal);

export function addRecordingsToCampaign(
    campaignId: string,
    filter: {
        scheme: string;
        host: string;
        port: number;
        path_prefix?: string;
    },
): Promise<AddRecordingsResponse> {
    return post<AddRecordingsResponse>(
        `${API_BASE}/campaigns/${resourceID(campaignId)}/recordings`,
        filter,
        readAddedRecordings,
    );
}

export function quickCreateCampaign(
    req: {
        name: string;
        filter: { scheme: string; host: string; port: number; path_prefix?: string };
    },
    key: string,
    signal?: AbortSignal,
) {
    return submitCampaignCreation("quick_create_campaign", key, JSON.stringify(req), signal);
}

export function updateCampaign(id: string, req: UpdateCampaignRequest): Promise<Campaign> {
    return post(`${API_BASE}/campaigns/${resourceID(id)}`, req, matching(readCampaign, "id", id));
}
