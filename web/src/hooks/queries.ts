import { readPollInterval } from "@/hooks/polling";
import { readCatalog, readDashboard } from "@/api/schemas";
import { useEffect, useMemo, useRef, useState } from "react";
import { mergeRecordingTreePages } from "@/utils/recordingTree";
import { useQuery, useMutation, useQueryClient, useInfiniteQuery, type QueryKey } from "@tanstack/react-query";
import type {
    Campaign,
    MutationCatalog,
    CampaignConfigSnapshot,
    CampaignStats,
    ConfigResponse,
    UpdateCampaignRequest,
    Finding,
    ArtifactPayload,
    LLMAnalysis,
    RecordingSession,
    AssignableRecordingKind,
    HealthResponse,
    FindingListParams,
} from "@/types/api";
import * as recordingsApi from "@/api/recordings";
import * as campaignsApi from "@/api/campaigns";
import * as findingsApi from "@/api/findings";
import * as healthApi from "@/api/health";
import * as configApi from "@/api/config";
import { get, API_BASE } from "@/api/client";
import { observeCampaignStats } from "@/utils/notifications";
import { statsBelongToRun } from "@/utils/campaignStatsRun";
import { assessmentKeys } from "./assessment";
import { useCampaignCommand } from "./campaignCommands";
import { useCampaignCreation } from "./campaignCreation";
import { createRecordingPollInterval } from "./recordingPolling";

export function useDashboardSummary() {
    return useQuery({
        queryKey: ["dashboard", "summary"],
        queryFn: ({ signal }) =>
            get<{
                recordings: number;
                campaigns: number;
                active_campaigns: number;
                findings: number;
                source?: "materialized_view";
                as_of?: string;
            }>(`${API_BASE}/dashboard/summary`, undefined, signal, readDashboard),
        refetchInterval: (query) => readPollInterval(query, 5_000),
    });
}

export function useRecordingChoices() {
    return useInfiniteQuery({
        queryKey: ["recordings", "choices"],
        queryFn: ({ pageParam, signal }) => recordingsApi.listRecordings({ limit: 50, offset: pageParam }, signal),
        initialPageParam: 0,
        getNextPageParam: (last, pages) =>
            last.length === 50 && pages.length * 50 <= 1_000_000 ? pages.length * 50 : undefined,
    });
}

export function useCampaignChoices() {
    return useInfiniteQuery({
        queryKey: ["campaigns", "choices"],
        queryFn: ({ pageParam, signal }) => campaignsApi.listCampaigns({ limit: 50, offset: pageParam }, signal),
        initialPageParam: 0,
        getNextPageParam: (last, pages) =>
            last.length === 50 && pages.length * 50 <= 1_000_000 ? pages.length * 50 : undefined,
    });
}

export const queryKeys = {
    recordings: {
        all: ["recordings"] as const,
        list: (params?: recordingsApi.RecordingListParams) => ["recordings", "list", params] as const,
        detail: (id: string, includeEntries = false) => ["recordings", "detail", id, includeEntries] as const,
        entries: (id: string, offset = 0) =>
            [
                "recordings",
                "entries",
                id,
                {
                    limit: recordingsApi.RECORDING_ENTRY_PAGE_SIZE,
                    offset,
                    max_body_bytes: recordingsApi.RECORDING_PREVIEW_BODY_BYTES,
                },
            ] as const,
        tree: ["recordings", "tree"] as const,
        treePages: (limit = 50) => ["recordings", "tree", "pages", { limit }] as const,
    },
    campaigns: {
        all: ["campaigns"] as const,
        list: <T extends Record<string, unknown> = Record<string, unknown>>(params?: T) =>
            ["campaigns", "list", params] as const,
        lastRead: (params?: { status?: string; limit?: number; offset?: number }) =>
            ["campaigns", "last-read", params] as const,
        detail: (id: string) => ["campaigns", "detail", id] as const,
        stats: (id: string) => ["campaigns", "stats", id] as const,
        visualization: (id: string) => ["campaigns", "visualization", id] as const,
        timeline: (id: string, offset = 0) => ["campaigns", "timeline", id, offset] as const,
        config: (id: string) => ["campaigns", "config", id] as const,
        findings: <T extends Record<string, unknown> = Record<string, unknown>>(id: string, params?: T) =>
            ["campaigns", "findings", id, params] as const,
    },
    findings: {
        all: ["findings"] as const,
        list: <T extends Record<string, unknown> = Record<string, unknown>>(params?: T) =>
            ["findings", "list", params] as const,
        detail: (id: string) => ["findings", "detail", id] as const,
        artifact: (id: string) => ["findings", "artifact", id] as const,
        evidence: (id: string) => ["findings", "evidence", id] as const,
    },
    health: ["health"] as const,
    config: ["config"] as const,
};

function useInvalidatingMutation<TData, TVariables>(
    mutationFn: (variables: TVariables) => Promise<TData>,
    keys: readonly QueryKey[] | ((variables: TVariables) => readonly QueryKey[]),
) {
    const qc = useQueryClient();
    return useMutation({
        mutationFn: (variables: TVariables) => mutationFn(variables),
        onSuccess: (_data, variables) => {
            const affected = typeof keys === "function" ? keys(variables) : keys;
            for (const queryKey of affected) void qc.invalidateQueries({ queryKey });
        },
    });
}

export function useRecordings(params?: recordingsApi.RecordingListParams) {
    const refetchInterval = useMemo(createRecordingPollInterval, []);
    return useQuery<RecordingSession[]>({
        queryKey: queryKeys.recordings.list(params),
        queryFn: ({ signal }) => recordingsApi.listRecordings(params, signal),
        refetchInterval,
        refetchIntervalInBackground: false,
        retry: false,
    });
}

export function useRecording(id: string, includeEntries = false) {
    return useQuery<RecordingSession>({
        queryKey: queryKeys.recordings.detail(id, includeEntries),
        queryFn: ({ signal }) => recordingsApi.getRecording(id, includeEntries, 65536, signal),
        enabled: !!id,
    });
}

// Releasing an observed page aborts its read and removes its payload from the cache.
export function useRecordingEntries(id: string, offset = 0) {
    return useQuery({
        queryKey: queryKeys.recordings.entries(id, offset),
        queryFn: ({ signal }) => recordingsApi.getRecordingEntries(id, { offset }, signal),
        enabled: !!id,
        gcTime: 0,
        retry: false,
        refetchOnWindowFocus: false,
        refetchOnReconnect: false,
    });
}

// Classification returns metadata only; an already loaded preview keeps its entries.
export function useSetRecordingKind() {
    const client = useQueryClient();
    return useMutation({
        retry: false,
        mutationFn: ({ id, kind }: { id: string; kind: AssignableRecordingKind }) =>
            recordingsApi.setRecordingKind(id, kind),
        onMutate: ({ id }) => client.cancelQueries({ queryKey: ["recordings", "detail", id] }),
        onSuccess: (updated, { id }) => {
            const metadata = { ...updated };
            delete metadata.entries;
            client.setQueriesData<RecordingSession>({ queryKey: ["recordings", "detail", id] }, (cached) =>
                cached ? { ...cached, ...metadata } : cached,
            );
            void client.invalidateQueries({ queryKey: queryKeys.recordings.all });
        },
    });
}

export function useRecordingsTree() {
    const query = useInfiniteQuery({
        queryKey: queryKeys.recordings.treePages(),
        queryFn: ({ pageParam, signal }) => recordingsApi.getRecordingsTreePage(pageParam, signal),
        initialPageParam: 0,
        getNextPageParam: (last) => last.next_offset,
        retry: false,
        refetchOnWindowFocus: false,
        refetchOnReconnect: false,
        refetchOnMount: false,
    });
    const data = useMemo(() => (query.data ? mergeRecordingTreePages(query.data.pages) : undefined), [query.data]);
    return { ...query, data, pagesLoaded: query.data?.pages.length ?? 0 };
}

export function useImportRecordings() {
    return useInvalidatingMutation(recordingsApi.importRecordings, [queryKeys.recordings.all]);
}

export function useImportHAR() {
    return useInvalidatingMutation(
        ({ file, excludePatterns }: { file: File; excludePatterns?: string }) =>
            recordingsApi.importHAR(file, excludePatterns),
        [queryKeys.recordings.all],
    );
}

export function useImportOpenAPI() {
    return useInvalidatingMutation(
        ({ file, baseURL }: { file: File; baseURL?: string }) => recordingsApi.importOpenAPI(file, baseURL),
        [queryKeys.recordings.all],
    );
}

export function useDeleteRecording() {
    return useInvalidatingMutation(recordingsApi.deleteRecording, [queryKeys.recordings.all]);
}

export function useDeleteRecordingsByPrefix() {
    return useInvalidatingMutation(recordingsApi.deleteRecordingsByPrefix, [queryKeys.recordings.all]);
}

export function useCampaigns(params?: { status?: string; limit?: number; offset?: number }) {
    const client = useQueryClient();
    const readKey = queryKeys.campaigns.lastRead(params);
    // Cache edits (for example optimistic renames) are not successful server reads.
    const lastRead = useQuery<number | null>({
        queryKey: readKey,
        queryFn: () => null,
        enabled: false,
        initialData: null,
    });
    const query = useQuery<Campaign[]>({
        queryKey: queryKeys.campaigns.list(params),
        queryFn: async ({ signal }) => {
            const rows = await campaignsApi.listCampaigns(params, signal);
            signal.throwIfAborted();
            client.setQueryData(readKey, Date.now());
            return rows;
        },
        staleTime: 10_000,
    });
    return { ...query, lastSuccessfulReadAt: lastRead.data };
}

export function useCampaign(id: string) {
    return useQuery<Campaign>({
        queryKey: queryKeys.campaigns.detail(id),
        queryFn: ({ signal }) => campaignsApi.getCampaign(id, signal),
        enabled: !!id,
    });
}

export function useCampaignConfig(id: string) {
    return useQuery<CampaignConfigSnapshot>({
        queryKey: queryKeys.campaigns.config(id),
        queryFn: ({ signal }) => campaignsApi.getCampaignConfig(id, signal),
        enabled: !!id,
    });
}

export function useCampaignStats(id: string, enabled = true, refetchInterval: number | false = 5_000) {
    const client = useQueryClient();
    const run = useQuery({
        queryKey: queryKeys.campaigns.detail(id),
        enabled: false,
        select: (campaign: Campaign) => campaign.active_run_id,
    });
    const query = useQuery({
        queryKey: queryKeys.campaigns.stats(id),
        queryFn: async ({ signal }) => {
            const stats = await campaignsApi.getCampaignStats(id, signal);
            const currentRun = () => client.getQueryData<Campaign>(queryKeys.campaigns.detail(id))?.active_run_id;
            if ((stats.run_id && stats.run_id !== currentRun()) || !statsBelongToRun(stats, currentRun())) {
                // Fallback polling also discovers runs started while SSE was unavailable.
                await client.invalidateQueries(
                    { queryKey: queryKeys.campaigns.detail(id), exact: true },
                    { cancelRefetch: false },
                );
                if (!statsBelongToRun(stats, currentRun()))
                    throw new Error("Statistics for the current campaign run are not available yet.");
            }
            return stats;
        },
        // A cached previous snapshot stays hidden while current-run statistics are loading.
        select: (stats: CampaignStats) => (statsBelongToRun(stats, run.data) ? stats : undefined),
        enabled: !!id && enabled,
        refetchInterval: (query) => readPollInterval(query, refetchInterval),
    });
    useEffect(() => {
        if (query.data?.campaign_id === id) observeCampaignStats(query.data);
    }, [query.data, id]);
    return query;
}

export function useCampaignFindings(
    id: string,
    params?: Omit<FindingListParams, "campaign_id">,
    refetchInterval: number | false = 2_000,
) {
    return useQuery<Finding[]>({
        queryKey: queryKeys.campaigns.findings(id, params),
        queryFn: ({ signal }) => campaignsApi.getCampaignFindings(id, params, signal),
        enabled: !!id,
        refetchInterval: (query) => readPollInterval(query, refetchInterval),
    });
}

export function useCreateCampaign() {
    return useCampaignCreation("create_campaign");
}

export const useStartCampaign = (id?: string) => useCampaignCommand("start", id);
export const useStopCampaign = (id?: string) => useCampaignCommand("stop", id);

export function useAddRecordingsToCampaign() {
    return useInvalidatingMutation(
        ({
            campaignId,
            filter,
        }: {
            campaignId: string;
            filter: Parameters<typeof campaignsApi.addRecordingsToCampaign>[1];
        }) => campaignsApi.addRecordingsToCampaign(campaignId, filter),
        [queryKeys.campaigns.all],
    );
}

export function useUpdateCampaign() {
    return useInvalidatingMutation(
        ({ id, req }: { id: string; req: UpdateCampaignRequest }) => campaignsApi.updateCampaign(id, req),
        ({ id }) => [queryKeys.campaigns.detail(id), queryKeys.campaigns.all, queryKeys.campaigns.config(id)],
    );
}

export function useQuickCreateCampaign() {
    return useCampaignCreation("quick_create_campaign");
}

export function useFindings(params?: FindingListParams) {
    return useQuery<Finding[]>({
        queryKey: queryKeys.findings.list(params),
        queryFn: ({ signal }) => findingsApi.listFindings(params, signal),
        refetchInterval: (query) => readPollInterval(query, 2_000),
    });
}

export const REPRODUCTION_POLL_LIMIT_MS = 120_000;

export function useFinding(id: string) {
    const qc = useQueryClient();
    const [expired, setExpired] = useState({ id, value: false });
    const pollWindow = useRef({ id: "", deadline: 0, active: false });
    const pollingExpired = expired.id === id && expired.value;
    const query = useQuery<Finding>({
        queryKey: queryKeys.findings.detail(id),
        queryFn: ({ signal }) => findingsApi.getFinding(id, signal),
        enabled: !!id,
        refetchInterval: (current) => {
            const status = current.state.data?.reproduce_status;
            const pending = status === "ENQUEUED" || status === "RUNNING";
            return pending &&
                !pollingExpired &&
                (pollWindow.current.id !== id || Date.now() < pollWindow.current.deadline)
                ? 2_000
                : false;
        },
    });
    const pending = query.data?.reproduce_status === "ENQUEUED" || query.data?.reproduce_status === "RUNNING";

    // Poll only active reproductions, with one wall-clock budget per pending cycle.
    useEffect(() => {
        setExpired({ id, value: false });
        if (!pending) {
            if (pollWindow.current.id === id && pollWindow.current.active) {
                void qc.invalidateQueries({ queryKey: queryKeys.findings.evidence(id) });
                void qc.invalidateQueries({ queryKey: queryKeys.findings.artifact(id) });
                void qc.invalidateQueries({ queryKey: assessmentKeys.features(id) });
                void qc.invalidateQueries({ queryKey: ["findings", "list"] });
            }
            pollWindow.current = { id, deadline: 0, active: false };
            return;
        }
        pollWindow.current = { id, deadline: Date.now() + REPRODUCTION_POLL_LIMIT_MS, active: true };
        const timer = setTimeout(() => setExpired({ id, value: true }), REPRODUCTION_POLL_LIMIT_MS);
        return () => clearTimeout(timer);
    }, [id, pending, qc]);

    return { ...query, reproductionPollingExpired: pollingExpired };
}

export function useFindingEvidence(id: string) {
    return useQuery({
        queryKey: queryKeys.findings.evidence(id),
        queryFn: ({ signal }) => findingsApi.getFindingEvidence(id, signal),
        enabled: !!id,
        retry: false,
    });
}

export function useFindingArtifact(id: string, enabled = true) {
    return useQuery<ArtifactPayload | null>({
        queryKey: queryKeys.findings.artifact(id),
        queryFn: async ({ signal }) => (await findingsApi.getFindingArtifact(id, signal)) ?? null,
        enabled: !!id && enabled,
    });
}

export function useReproduceFinding() {
    const qc = useQueryClient();
    return useMutation({
        mutationFn: ({ id, runs }: { id: string; runs?: number }) => findingsApi.reproduceFinding(id, runs),
        onSuccess: (data, { id }) => {
            qc.setQueryData<Finding>(queryKeys.findings.detail(id), (old) =>
                old ? { ...old, reproduce_status: data.reproduce_status } : old,
            );
            void qc.invalidateQueries({
                queryKey: queryKeys.findings.detail(id),
            });
        },
    });
}

export function useAnalyzeFinding() {
    const qc = useQueryClient();
    return useMutation({
        mutationFn: (id: string) => findingsApi.analyzeFinding(id),
        onSuccess: (_data: LLMAnalysis, id: string) => {
            void qc.invalidateQueries({
                queryKey: queryKeys.findings.detail(id),
            });
        },
        onSettled: (_data, _error, id) => {
            void qc.invalidateQueries({ queryKey: assessmentKeys.analyses(id) });
        },
    });
}

export function useHealth() {
    return useQuery<HealthResponse>({
        queryKey: queryKeys.health,
        queryFn: ({ signal }) => healthApi.getHealth(signal),
        refetchInterval: (query) => readPollInterval(query, 30_000),
    });
}

export function useConfig() {
    return useQuery<ConfigResponse>({
        queryKey: queryKeys.config,
        queryFn: ({ signal }) => configApi.getConfig(signal),
        staleTime: 60_000,
    });
}

// Saving a file cannot change or invalidate the process's startup snapshot.
export function useRuntimeSettings() {
    return useQuery({
        queryKey: ["config-runtime"],
        queryFn: ({ signal }) => configApi.getRuntimeSettings(signal),
        staleTime: Infinity,
        refetchOnMount: "always",
        retry: false,
        refetchOnWindowFocus: false,
        refetchOnReconnect: false,
    });
}

export function useUpdateConfig() {
    return useInvalidatingMutation(configApi.updateConfig, [queryKeys.config]);
}

export function useMutationCatalog() {
    return useQuery({
        queryKey: ["catalog", "mutations"],
        queryFn: ({ signal }) => get<MutationCatalog>(`${API_BASE}/catalog/mutations`, undefined, signal, readCatalog),
        staleTime: 60_000,
    });
}
