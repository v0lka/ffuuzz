import { listFindingOccurrences } from "@/api/findingOccurrences";
import { useEffect, useRef, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { deleteCampaignRunInputs, getCampaignRun, listCampaignRuns } from "@/api/campaignRuns";
import type { CampaignStatus } from "@/types/api";
import type { CampaignRun } from "@/types/control-api.generated";

export const campaignRunKeys = {
    all: (id: string) => ["campaigns", "runs", id] as const,
    page: (id: string, offset: number) => ["campaigns", "runs", id, "page", offset] as const,
    detail: (id: string, run: string) => ["campaigns", "runs", id, "detail", run] as const,
};
const active = (status?: string) => status === "STARTING" || status === "RUNNING" || status === "STOPPING";
const terminal = (status?: string) => status === "FINISHED" || status === "STOPPED" || status === "FAILED";
const options = {
    retry: false,
    staleTime: 5_000,
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
    refetchIntervalInBackground: false,
} as const;

// Run observations stop polling at terminal outcomes or read errors.
export function useCampaignRuns(id: string, offset: number, status?: CampaignStatus) {
    return useQuery({
        queryKey: campaignRunKeys.page(id, offset),
        queryFn: ({ signal }) => listCampaignRuns(id, offset, signal),
        enabled: !!id,
        ...options,
        refetchInterval: (current) =>
            !current.state.error && (active(status) || current.state.data?.some((run) => active(run.status)))
                ? 5_000
                : false,
    });
}
export function useCampaignRun(id: string, run: string) {
    return useQuery({
        queryKey: campaignRunKeys.detail(id, run),
        queryFn: ({ signal }) => getCampaignRun(id, run, signal),
        enabled: !!id && !!run,
        ...options,
        refetchInterval: (current) => (!current.state.error && active(current.state.data?.status) ? 5_000 : false),
    });
}

// Expiry disables repeats even while a terminal run has no background polling.
export function useRunInputAvailability(run: CampaignRun) {
    const [tick, setTick] = useState(0);
    const expires = run.inputs_expire_at ? Date.parse(run.inputs_expire_at) : undefined;
    useEffect(() => {
        if (!run.inputs_retained || expires === undefined || expires <= Date.now()) return;
        const timer = setTimeout(
            () => setTick((value) => value + 1),
            Math.min(expires - Date.now() + 1, 2_000_000_000),
        );
        return () => clearTimeout(timer);
    }, [expires, run.inputs_retained, tick]);
    return expires !== undefined && expires <= Date.now()
        ? "expired"
        : run.inputs_retained
          ? "available"
          : "unavailable";
}

// An acknowledged deletion updates every cached page without removing the run history.
export function useDeleteCampaignRunInputs(campaignId: string, runId: string) {
    const client = useQueryClient();
    return useMutation({
        retry: false,
        mutationFn: () => deleteCampaignRunInputs(campaignId, runId),
        onSuccess: async () => {
            await client.cancelQueries({ queryKey: campaignRunKeys.all(campaignId) });
            const removeInputs = (run: CampaignRun) =>
                run.id === runId ? { ...run, inputs_retained: false, inputs_expire_at: undefined } : run;
            client.setQueriesData<CampaignRun | CampaignRun[]>(
                { queryKey: campaignRunKeys.all(campaignId) },
                (cached) =>
                    !cached ? cached : Array.isArray(cached) ? cached.map(removeInputs) : removeInputs(cached),
            );
            void client.invalidateQueries({ queryKey: campaignRunKeys.all(campaignId) });
        },
    });
}

// REST completion and a newly observed run invalidate the same history as SSE.
export function useCampaignRunChanges(id: string, status?: CampaignStatus, activeRunId?: string) {
    const client = useQueryClient();
    const previous = useRef({ id, status, activeRunId });
    useEffect(() => {
        const before = previous.current;
        if (
            before.id === id &&
            ((active(before.status) && terminal(status)) || (before.activeRunId !== activeRunId && !!activeRunId))
        )
            void client.invalidateQueries({ queryKey: campaignRunKeys.all(id) }, { cancelRefetch: false });
        previous.current = { id, status, activeRunId };
    }, [id, status, activeRunId, client]);
}

export const findingOccurrenceKeys = {
    all: (campaignId: string) => ["findings", "occurrences", campaignId] as const,
    page: (campaignId: string, id: string, offset: number) =>
        ["findings", "occurrences", campaignId, id, offset] as const,
};

// Expanded observations poll slowly and stop automatically after any read error.
export function useFindingOccurrences(id: string, campaignId: string, offset: number, enabled: boolean) {
    return useQuery({
        queryKey: findingOccurrenceKeys.page(campaignId, id, offset),
        queryFn: ({ signal }) => listFindingOccurrences(id, campaignId, offset, signal),
        enabled: !!id && !!campaignId && enabled,
        ...options,
        refetchInterval: (current) => (enabled && !current.state.error ? 10_000 : false),
    });
}
