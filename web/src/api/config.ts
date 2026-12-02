import { readConfig, readRuntimeSettings } from "./schemas";
import { get, put, API_BASE } from "./client";
import type { ConfigResponse, ConfigUpdateRequest, ConfigSaveResponse, RuntimeSettings } from "@/types/api";
import { readConfigSave } from "./mutationSchemas";

export function getConfig(signal?: AbortSignal): Promise<ConfigResponse> {
    return get<ConfigResponse>(`${API_BASE}/config`, undefined, signal, readConfig);
}

export function updateConfig(req: ConfigUpdateRequest): Promise<ConfigSaveResponse> {
    return put(`${API_BASE}/config`, req, readConfigSave);
}

// This immutable startup snapshot is separate from the literal saved file.
export function getRuntimeSettings(signal?: AbortSignal): Promise<RuntimeSettings> {
    return get(`${API_BASE}/config/runtime`, undefined, signal, readRuntimeSettings);
}
