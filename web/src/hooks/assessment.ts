import { useInfiniteQuery, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import {
    createFindingReview,
    getCampaignDataset,
    getFindingFeatures,
    getFindingAnalysisInput,
    getFindingAnalysisAttempt,
    listFindingAnalyses,
    listFindingReviews,
} from "@/api/assessment";
import type { FindingAnalysisAttempt, ReviewInput } from "@/types/assessment";

// Keys contain only public identities; drafts remain in the open review form.
export const assessmentKeys = {
    reviews: (id: string) => ["findings", "reviews", id] as const,
    analyses: (id: string) => ["findings", "analyses", id] as const,
    analysisInput: (id: string, attemptId: string) => ["findings", "analysisInput", id, attemptId] as const,
    analysisDetail: (id: string, attemptId: string) => ["findings", "analysisDetail", id, attemptId] as const,
    features: (id: string) => ["findings", "features", id] as const,
    dataset: (id: string, offset: number) => ["campaigns", "dataset", id, offset] as const,
};
const nextPage = <T>(last: T[], pages: T[][]) =>
    last.length === 20 && pages.length * 20 <= 1_000_000 ? pages.length * 20 : undefined;
export const useFindingReviews = (id: string, enabled: boolean) =>
    useInfiniteQuery({
        queryKey: assessmentKeys.reviews(id),
        queryFn: ({ pageParam, signal }) => listFindingReviews(id, pageParam, signal),
        enabled: !!id && enabled,
        initialPageParam: 0,
        getNextPageParam: nextPage,
        retry: false,
    });
export const useFindingFeatures = (id: string, enabled: boolean) =>
    useQuery({
        queryKey: assessmentKeys.features(id),
        queryFn: ({ signal }) => getFindingFeatures(id, signal),
        enabled: !!id && enabled,
        retry: false,
    });
export const useFindingAnalyses = (id: string, enabled: boolean, pending: boolean) =>
    useInfiniteQuery({
        queryKey: assessmentKeys.analyses(id),
        queryFn: ({ pageParam, signal }) => listFindingAnalyses(id, pageParam, signal),
        enabled: !!id && enabled,
        initialPageParam: 0,
        getNextPageParam: nextPage,
        retry: false,
        refetchInterval: (query) =>
            !query.state.error &&
            (pending || query.state.data?.pages.some((rows) => rows.some((row) => row.status === "running")))
                ? 2000
                : false,
    });
export const useCampaignDataset = (id: string, offset: number) =>
    useQuery({
        queryKey: assessmentKeys.dataset(id, offset),
        queryFn: ({ signal }) => getCampaignDataset(id, offset, signal),
        enabled: !!id,
        retry: false,
    });

export const useFindingAnalysisAttempt = (id: string, attemptId: string, visible = true) =>
    useQuery({
        queryKey: assessmentKeys.analysisDetail(id, attemptId),
        queryFn: ({ signal }) => getFindingAnalysisAttempt(id, attemptId, signal),
        enabled: !!id && !!attemptId && visible,
        retry: false,
        refetchOnWindowFocus: false,
        refetchInterval: (query) => (!query.state.error && query.state.data?.status === "running" ? 2000 : false),
    });

// Input is immutable and loaded only through a deliberate action, with no background reloads.
export const useFindingAnalysisInput = (id: string, attempt: FindingAnalysisAttempt, enabled: boolean) =>
    useQuery({
        queryKey: assessmentKeys.analysisInput(id, attempt.id),
        queryFn: ({ signal }) => getFindingAnalysisInput(id, attempt, signal),
        enabled: !!id && enabled,
        retry: false,
        staleTime: Infinity,
        gcTime: 0,
        refetchOnWindowFocus: false,
        refetchOnReconnect: false,
    });

// Conflicts trigger a read, never an automatic resubmission with a newer revision.
export function useCreateFindingReview(id: string, campaignID: string) {
    const qc = useQueryClient();
    return useMutation({
        mutationFn: (input: ReviewInput) => createFindingReview(id, input),
        retry: false,
        onSuccess: () => {
            void qc.invalidateQueries({ queryKey: ["campaigns", "dataset", campaignID] });
        },
        // A conflict can also mean another reviewer changed the latest projection.
        onSettled: () =>
            Promise.all([
                qc.invalidateQueries({ queryKey: assessmentKeys.reviews(id) }),
                qc.invalidateQueries({ queryKey: ["findings", "detail", id] }),
                qc.invalidateQueries({ queryKey: ["findings", "list"] }),
                qc.invalidateQueries({ queryKey: ["campaigns", "findings", campaignID] }),
            ]),
    });
}
