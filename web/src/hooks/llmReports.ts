import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { assertCurrentAPIAccess, getAPIAccessRevision } from "@/api/access";
import {
    cancelLLMReport,
    createLLMReport,
    getLLMReport,
    hasUnknownReportOutcome,
    listLLMReports,
} from "@/api/llmReports";
import { isActiveLLMReport, type LLMReportInput } from "@/types/llmReports";

export const llmReportKeys = {
    lists: (campaignId: string) => ["llmReports", "campaign", campaignId] as const,
    list: (campaignId: string, offset: number) => [...llmReportKeys.lists(campaignId), offset] as const,
    detail: (campaignId: string, id: string) => ["llmReports", "detail", campaignId, id] as const,
};
const readOptions = { retry: false, refetchOnWindowFocus: false, refetchOnReconnect: false } as const;

// Only active reports poll; terminal outcomes and read errors stop the timer.
export const useLLMReports = (campaignId: string, offset: number, visible = true) =>
    useQuery({
        queryKey: llmReportKeys.list(campaignId, offset),
        queryFn: ({ signal }) => listLLMReports(campaignId, offset, signal),
        enabled: !!campaignId && visible,
        ...readOptions,
        refetchInterval: (query) => (!query.state.error && query.state.data?.some(isActiveLLMReport) ? 2000 : false),
    });
export const useLLMReport = (campaignId: string, id: string, visible = true) =>
    useQuery({
        queryKey: llmReportKeys.detail(campaignId, id),
        queryFn: ({ signal }) => getLLMReport(campaignId, id, signal),
        enabled: !!campaignId && !!id && visible,
        ...readOptions,
        refetchInterval: (query) =>
            !query.state.error && query.state.data && isActiveLLMReport(query.state.data) ? 2000 : false,
    });

function newLLMReportKey() {
    return (
        "ffuuzz-report-" +
        Array.from(crypto.getRandomValues(new Uint8Array(16)), (byte) => byte.toString(16).padStart(2, "0")).join("")
    );
}
type ReportDelivery = { key: string; delivery: number };
type ReportApproval = ReportDelivery & { revision: number };
type ReportAttempt =
    | ({ phase: "sending" | "unknown"; input: LLMReportInput } & ReportDelivery)
    | { phase: "accepted"; reportId: string };

export function useCreateLLMReport(campaignId: string) {
    const qc = useQueryClient();
    const stateKey = ["local-command", "llm-report", campaignId] as const;
    // The command entry keeps only selected IDs, the request key or an accepted report ID.
    const attempt = useQuery<ReportAttempt | null>({
        queryKey: stateKey,
        queryFn: () => null,
        enabled: false,
        initialData: null,
        staleTime: Infinity,
        gcTime: 300_000,
    });
    const mutation = useMutation({
        mutationFn: async ({
            input,
            after,
            revision,
        }: {
            input: LLMReportInput | "retry";
            after?: ReportApproval;
            revision: number;
        }) => {
            assertCurrentAPIAccess(revision);
            const previous = qc.getQueryData<ReportAttempt | null>(stateKey);
            if (previous?.phase === "sending" || previous?.phase === "accepted") return;
            // A fresh command requires approval after the latest delivery, even on the same key.
            if (
                previous?.phase === "unknown" &&
                input !== "retry" &&
                (after?.revision !== revision || previous.key !== after.key || previous.delivery !== after.delivery)
            )
                return;
            const frozen =
                input === "retry"
                    ? previous && { ...previous, delivery: previous.delivery + 1 }
                    : { key: newLLMReportKey(), delivery: 1, input };
            if (!frozen) return;
            qc.setQueryData(stateKey, { ...frozen, phase: "sending" } satisfies ReportAttempt);
            let report;
            try {
                report = await createLLMReport(campaignId, frozen.input, frozen.key);
            } catch (error) {
                const uncertain = input === "retry" || hasUnknownReportOutcome(error);
                qc.setQueryData(stateKey, uncertain ? ({ ...frozen, phase: "unknown" } satisfies ReportAttempt) : null);
                assertCurrentAPIAccess(revision);
                throw error;
            }
            qc.setQueryData(stateKey, { phase: "accepted", reportId: report.report_id } satisfies ReportAttempt);
            // A receipt identity can survive reauthentication. The report itself cannot.
            assertCurrentAPIAccess(revision);
            qc.setQueryData(llmReportKeys.detail(campaignId, report.report_id), report);
            return report.report_id;
        },
        retry: false,
        onSettled: () => {
            void qc.invalidateQueries({ queryKey: llmReportKeys.lists(campaignId) });
        },
    });
    const acknowledge = (reportId: string) => {
        const current = qc.getQueryData<ReportAttempt | null>(stateKey);
        if (current?.phase === "accepted" && current.reportId === reportId) qc.setQueryData(stateKey, null);
    };
    return {
        attempt: attempt.data,
        submit: (input: LLMReportInput | "retry", after?: ReportApproval) =>
            mutation.mutateAsync({ input, after, revision: getAPIAccessRevision() }),
        error: mutation.error,
        acknowledge,
    };
}
export function useCancelLLMReport(campaignId: string) {
    const qc = useQueryClient();
    return useMutation({
        mutationFn: async (id: string) => {
            const revision = getAPIAccessRevision();
            assertCurrentAPIAccess(revision);
            let report;
            try {
                report = await cancelLLMReport(campaignId, id);
            } finally {
                assertCurrentAPIAccess(revision);
            }
            const key = llmReportKeys.detail(campaignId, report.report_id);
            // A poll started before cancellation must not restore the active state.
            await qc.cancelQueries({ queryKey: key, exact: true }, { revert: false });
            assertCurrentAPIAccess(revision);
            qc.setQueryData(key, report);
        },
        retry: false,
        onSettled: () => {
            void qc.invalidateQueries({ queryKey: llmReportKeys.lists(campaignId) });
        },
    });
}
