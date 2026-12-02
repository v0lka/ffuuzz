import { useCallback } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import {
    cancelAnalysisJob,
    createAnalysisJob,
    getAnalysisJob,
    listAnalysisJobItems,
    listAnalysisJobs,
    retryAnalysisJob,
} from "@/api/analysisJobs";
import { assertCurrentAPIAccess, getAPIAccessRevision } from "@/api/access";
import { isActiveAnalysisJob, type AnalysisJob, type AnalysisJobInput } from "@/types/analysisJobs";

export const analysisJobKeys = {
    lists: (campaignId: string) => ["analysisJobs", "campaign", campaignId] as const,
    list: (campaignId: string, offset: number) => [...analysisJobKeys.lists(campaignId), offset] as const,
    detail: (id: string) => ["analysisJobs", "detail", id] as const,
    items: (id: string) => ["analysisJobs", "items", id] as const,
    page: (id: string, offset: number) => [...analysisJobKeys.items(id), offset] as const,
};

// Poll active receipts only. Read failures pause automatic polling, never the job.
export const useAnalysisJobs = (campaignId: string, offset: number) =>
    useQuery({
        queryKey: analysisJobKeys.list(campaignId, offset),
        queryFn: ({ signal }) => listAnalysisJobs(campaignId, offset, signal),
        enabled: !!campaignId,
        retry: false,
        refetchOnWindowFocus: false,
        refetchOnReconnect: false,
        refetchInterval: (query) => (!query.state.error && query.state.data?.some(isActiveAnalysisJob) ? 2000 : false),
    });
export const useAnalysisJob = (id: string) =>
    useQuery({
        queryKey: analysisJobKeys.detail(id),
        queryFn: ({ signal }) => getAnalysisJob(id, signal),
        enabled: !!id,
        retry: false,
        refetchOnWindowFocus: false,
        refetchOnReconnect: false,
        refetchInterval: (query) =>
            !query.state.error && query.state.data && isActiveAnalysisJob(query.state.data) ? 2000 : false,
    });
export const useAnalysisJobItems = (id: string, offset: number, active: boolean) =>
    useQuery({
        queryKey: analysisJobKeys.page(id, offset),
        queryFn: ({ signal }) => listAnalysisJobItems(id, offset, signal),
        enabled: !!id,
        retry: false,
        refetchOnWindowFocus: false,
        refetchOnReconnect: false,
        refetchInterval: (query) => (!query.state.error && active ? 2000 : false),
    });

type AnalysisAttempt =
    | { phase: "sending" | "unknown"; key: string; input?: AnalysisJobInput }
    | { phase: "accepted"; jobId: string };

// Keep submission identity outside the protected read cache and outside the form.
export function useAnalysisJobSubmission(campaignId: string, parentId?: string) {
    const qc = useQueryClient();
    const stateKey = ["local-command", "analysis-job", campaignId, parentId] as const;
    const attempt = useQuery<AnalysisAttempt | null>({
        queryKey: stateKey,
        queryFn: () => null,
        enabled: false,
        initialData: null,
        gcTime: 300_000,
        staleTime: Infinity,
    }).data;
    const mutation = useMutation({
        mutationFn: async (input?: AnalysisJobInput) => {
            const revision = getAPIAccessRevision();
            assertCurrentAPIAccess(revision);
            const previous = qc.getQueryData<AnalysisAttempt | null>(stateKey);
            if (previous?.phase === "accepted") return previous.jobId;
            if (previous?.phase === "sending") return;
            const draft = previous ?? { key: newAnalysisJobKey(), input };
            if (!parentId && !draft.input) return;
            qc.setQueryData(stateKey, { ...draft, phase: "sending" } satisfies AnalysisAttempt);
            // Only the submission that still owns the key may settle it.
            const ownsAttempt = () => {
                const current = qc.getQueryData<AnalysisAttempt | null>(stateKey);
                return current?.phase === "sending" && current.key === draft.key;
            };
            let job: AnalysisJob;
            try {
                job = parentId
                    ? await retryAnalysisJob(parentId, draft.key)
                    : await createAnalysisJob(campaignId, draft.input!, draft.key);
            } catch (error) {
                if (ownsAttempt()) qc.setQueryData(stateKey, { ...draft, phase: "unknown" } satisfies AnalysisAttempt);
                throw error;
            }
            if (!ownsAttempt()) return;
            qc.setQueryData(stateKey, { phase: "accepted", jobId: job.job_id } satisfies AnalysisAttempt);
            return job.job_id;
        },
        retry: false,
        onSettled: () => {
            void qc.invalidateQueries({ queryKey: analysisJobKeys.lists(campaignId) });
        },
    });
    return {
        attempt,
        error: mutation.error,
        submit: mutation.mutateAsync,
        acknowledge: (id: string) => {
            const current = qc.getQueryData<AnalysisAttempt | null>(stateKey);
            if (current?.phase === "accepted" && current.jobId === id) qc.setQueryData(stateKey, null);
        },
        discard: () => {
            if (qc.getQueryData<AnalysisAttempt | null>(stateKey)?.phase === "unknown") {
                qc.setQueryData(stateKey, null);
                mutation.reset();
            }
        },
    };
}

export function useCancelAnalysisJob() {
    const qc = useQueryClient();
    return useMutation({
        mutationFn: async (id: string) => {
            const revision = getAPIAccessRevision();
            assertCurrentAPIAccess(revision);
            const job = await cancelAnalysisJob(id);
            assertCurrentAPIAccess(revision);
            const detail = { queryKey: analysisJobKeys.detail(id), exact: true };
            // The acknowledgement can predate a terminal state already read by the UI.
            await qc.cancelQueries(detail, { revert: false });
            assertCurrentAPIAccess(revision);
            void qc.invalidateQueries(detail);
            void qc.invalidateQueries({ queryKey: analysisJobKeys.lists(job.campaign_id) });
            void qc.invalidateQueries({ queryKey: analysisJobKeys.items(id) });
        },
        retry: false,
    });
}

// An idempotency identity is not a credential and never goes to browser storage.
function newAnalysisJobKey() {
    const bytes = crypto.getRandomValues(new Uint8Array(16));
    return "ffuuzz-" + Array.from(bytes, (byte) => byte.toString(16).padStart(2, "0")).join("");
}
export function useRefreshAnalysisResults() {
    const qc = useQueryClient();
    return useCallback(
        (job: AnalysisJob) => {
            void qc.invalidateQueries({ queryKey: analysisJobKeys.items(job.job_id) });
            void qc.invalidateQueries({ queryKey: analysisJobKeys.lists(job.campaign_id) });
            void qc.invalidateQueries({ queryKey: ["findings", "list"] });
            void qc.invalidateQueries({ queryKey: ["findings", "detail"] });
            void qc.invalidateQueries({ queryKey: ["findings", "analyses"] });
            void qc.invalidateQueries({ queryKey: ["campaigns", "findings", job.campaign_id] });
        },
        [qc],
    );
}
