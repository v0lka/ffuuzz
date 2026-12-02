import { readHealth } from "./schemas";
import type { HealthResponse } from "@/types/api";
import { get } from "./client";

export function getHealth(signal?: AbortSignal): Promise<HealthResponse> {
    return get<HealthResponse>("/healthz", undefined, signal, readHealth);
}
