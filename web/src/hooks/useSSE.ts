import { campaignRunKeys, findingOccurrenceKeys } from "./campaignRuns";
import { readCampaignStats } from "@/api/schemas";
import { useCallback, useEffect, useRef, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import type { Campaign, CampaignStats } from "@/types/api";
import type { VisualizationResponse } from "@/types/visualization";
import { openEventStream, type EventStream } from "@/api/eventStream";
import { getAPIAccessRevision, useAPIAccessRevision, useAPIAuthRequired } from "@/api/access";
import { queryKeys } from "./queries";
import { observeCampaignStats } from "@/utils/notifications";
import { statsBelongToRun } from "@/utils/campaignStatsRun";
import { localAPIAvailableOffline } from "@/desktop";

export function totalFindings(stats: CampaignStats): number {
    return [
        stats.timeouts,
        stats.server_errors,
        stats.latency_regressions,
        stats.regex_matches,
        stats.status_code_changes,
        stats.response_size_changes,
        stats.header_changes,
        stats.response_diffs,
        stats.connection_errors,
        stats.open_redirects,
        stats.reflections,
        stats.isolation_forest_anomalies,
        stats.embedding_anomalies,
    ].reduce<number>((sum, value) => sum + (value ?? 0), 0);
}

// Reconnection observes a run; it never repeats a campaign command.
export type CampaignStreamPhase = "idle" | "connecting" | "live" | "waiting" | "offline" | "auth-required" | "complete";
interface ConnectionState {
    campaignId: string;
    phase: CampaignStreamPhase;
    retryAt: number | null;
    error: Error | null;
}
const terminal = (status?: string) => status === "FINISHED" || status === "STOPPED" || status === "FAILED";
const MIN_RETRY_MS = 1000;
const MAX_RETRY_MS = 30000;
const IDLE_TIMEOUT_MS = 15000;

export function useCampaignStream(campaignId: string, enabled: boolean) {
    const queryClient = useQueryClient();
    const accessRevision = useAPIAccessRevision();
    const authRequired = useAPIAuthRequired();
    // Observe the existing detail cache so external Start/Repeat can change runs while enabled stays true.
    const run = useQuery({
        queryKey: queryKeys.campaigns.detail(campaignId),
        enabled: false,
        select: (campaign: Campaign) => campaign.active_run_id,
    });
    const lifecycle = useRef({ campaignId, runId: run.data, enabled: false, complete: false });
    const retryAction = useRef<() => void>(() => undefined);
    const retry = useCallback(() => retryAction.current(), []);
    const [state, setState] = useState<ConnectionState>({ campaignId, phase: "idle", retryAt: null, error: null });

    useEffect(() => {
        if (lifecycle.current.campaignId !== campaignId)
            lifecycle.current = { campaignId, runId: run.data, enabled: false, complete: false };
        if (run.data && lifecycle.current.runId !== run.data) {
            lifecycle.current.runId = run.data;
            lifecycle.current.complete = false;
            // HTTP observations started for the previous run cannot replace this run's frames.
            for (const queryKey of [
                queryKeys.campaigns.detail(campaignId),
                queryKeys.campaigns.stats(campaignId),
                queryKeys.campaigns.visualization(campaignId),
            ])
                void queryClient.cancelQueries({ queryKey, exact: true }, { revert: false });
        }
        // A server-confirmed new active cycle permits streaming the same campaign again.
        if (enabled && !lifecycle.current.enabled) lifecycle.current.complete = false;
        lifecycle.current.enabled = enabled;
        let active = true,
            failures = 0,
            previousCount = -1,
            lastAttemptAt = -Infinity;
        let stream: EventStream | undefined;
        let timer: ReturnType<typeof setTimeout> | undefined;
        let watchdog: ReturnType<typeof setTimeout> | undefined;
        let checkingRun: Promise<void> | undefined;
        let lastRunCheckAt = -Infinity;
        const currentRun = () =>
            queryClient.getQueryData<Campaign>(queryKeys.campaigns.detail(campaignId))?.active_run_id ??
            lifecycle.current.runId;
        const checkRun = () => {
            if (checkingRun || Date.now() - lastRunCheckAt < MIN_RETRY_MS) return;
            lastRunCheckAt = Date.now();
            // A foreign frame may be delayed, or may announce work started in another client.
            checkingRun = queryClient
                .invalidateQueries(
                    { queryKey: queryKeys.campaigns.detail(campaignId), exact: true },
                    { cancelRefetch: false },
                )
                .finally(() => {
                    checkingRun = undefined;
                });
        };
        const publish = (phase: CampaignStreamPhase, retryAt: number | null = null, error: Error | null = null) => {
            if (active) setState({ campaignId, phase, retryAt, error });
        };
        const close = () => {
            clearTimeout(timer);
            clearTimeout(watchdog);
            const previous = stream;
            stream = undefined;
            previous?.close();
        };
        const invalidateFindings = () => {
            void queryClient.invalidateQueries({ queryKey: ["campaigns", "findings", campaignId] });
            void queryClient.invalidateQueries({ queryKey: ["findings", "list"] });
            void queryClient.invalidateQueries({ queryKey: ["campaigns", "timeline", campaignId] });
        };
        const finish = () => {
            lifecycle.current.complete = true;
            close();
            publish("complete");
            invalidateFindings();
            void queryClient.invalidateQueries({ queryKey: ["campaigns", "detail", campaignId] });
            void queryClient.invalidateQueries({ queryKey: ["campaigns", "list"] });
            void queryClient.invalidateQueries({ queryKey: queryKeys.campaigns.visualization(campaignId) });
            void queryClient.invalidateQueries({ queryKey: campaignRunKeys.all(campaignId) }, { cancelRefetch: false });
            void queryClient.invalidateQueries(
                { queryKey: findingOccurrenceKeys.all(campaignId) },
                { cancelRefetch: false },
            );
        };
        // null means a valid foreign-run frame; it must not fail or complete this stream.
        const update = (event: MessageEvent): CampaignStats | null | undefined => {
            if (!active || lifecycle.current.complete || getAPIAccessRevision() !== accessRevision) return;
            try {
                const parsed = readCampaignStats(JSON.parse(String(event.data)));
                if (parsed.campaign_id !== campaignId) return;
                const runId = currentRun();
                if ((parsed.run_id && !runId) || !statsBelongToRun(parsed, runId)) {
                    checkRun();
                    return null;
                }
                observeCampaignStats(parsed);
                // Older reads cannot restore a running status after a terminal event.
                for (const queryKey of [queryKeys.campaigns.stats(campaignId), queryKeys.campaigns.detail(campaignId)])
                    void queryClient.cancelQueries({ queryKey, exact: true }, { revert: false });
                queryClient.setQueryData(queryKeys.campaigns.stats(campaignId), parsed);
                if (parsed.execution?.visualization) {
                    void queryClient.cancelQueries(
                        { queryKey: queryKeys.campaigns.visualization(campaignId), exact: true },
                        { revert: false },
                    );
                    queryClient.setQueryData<VisualizationResponse>(queryKeys.campaigns.visualization(campaignId), {
                        campaign_id: campaignId,
                        status: parsed.status,
                        visualization: parsed.execution.visualization,
                    });
                }
                queryClient.setQueryData<Campaign>(queryKeys.campaigns.detail(campaignId), (old) =>
                    old ? { ...old, status: parsed.status } : old,
                );
                const count = parsed.execution?.visualization?.findings_total ?? totalFindings(parsed);
                if (count > previousCount) invalidateFindings();
                previousCount = count;
                return parsed;
            } catch {
                /* Ignore malformed events without treating them as healthy traffic. */
            }
        };
        const canConnect = () => {
            if (!active || !enabled || !campaignId || lifecycle.current.complete) return false;
            // REST polling may observe completion while a retry is waiting.
            const detail = queryClient.getQueryData<Campaign>(queryKeys.campaigns.detail(campaignId));
            if (terminal(detail?.status) && (!currentRun() || detail?.active_run_id === currentRun())) {
                finish();
                return false;
            }
            if (authRequired) {
                publish("auth-required", null, new Error("API access is required for live updates."));
                return false;
            }
            if (!localAPIAvailableOffline() && navigator.onLine === false) {
                publish(
                    "offline",
                    null,
                    new Error("You are offline. Live updates resume when the connection returns."),
                );
                return false;
            }
            return true;
        };
        const schedule = (delay: number, error: Error) => {
            close();
            if (!canConnect()) return;
            publish("waiting", Date.now() + delay, error);
            timer = setTimeout(connect, delay);
        };
        const backoff = (error: Error) => {
            const ceiling = Math.min(MAX_RETRY_MS, 1000 * 2 ** Math.min(++failures, 5));
            const delay = Math.max(MIN_RETRY_MS, Math.round(ceiling * (0.5 + Math.random() * 0.5)));
            schedule(delay, error);
        };
        const connect = () => {
            clearTimeout(timer);
            if (!canConnect()) return;
            lastAttemptAt = Date.now();
            publish("connecting");
            let firstMessageAt: number | undefined;
            const failed = () => {
                if (!active || stream !== current || lifecycle.current.complete) return;
                // A brief handshake or single frame does not reset a repeatedly failing connection.
                if (firstMessageAt !== undefined && Date.now() - firstMessageAt >= 10000) failures = 0;
                backoff(new Error("Live updates were interrupted. Saved results remain available."));
            };
            let current: EventStream;
            try {
                current = openEventStream(`/api/v1/campaigns/${encodeURIComponent(campaignId)}/stream`);
            } catch {
                backoff(new Error("Could not open live updates. Retrying automatically."));
                return;
            }
            stream = current;
            const armWatchdog = () => {
                clearTimeout(watchdog);
                watchdog = setTimeout(failed, IDLE_TIMEOUT_MS);
            };
            armWatchdog();
            current.onopen = () => {
                if (!active || stream !== current || lifecycle.current.complete) return;
                publish("live");
                armWatchdog();
            };
            current.onmessage = (event) => {
                if (!active || stream !== current || lifecycle.current.complete) return;
                const parsed = update(event);
                if (!parsed) return;
                firstMessageAt ??= Date.now();
                armWatchdog();
                if (terminal(parsed.status)) finish();
            };
            current.addEventListener("done", (event) => {
                if (!active || stream !== current || lifecycle.current.complete) return;
                const parsed = update(event);
                if (parsed === null) return;
                if (parsed && terminal(parsed.status)) finish();
                else failed();
            });
            current.onerror = failed;
        };
        // Manual and online recovery share the same minimum interval and one pending timer.
        retryAction.current = () => {
            if (!active || stream || !canConnect()) return;
            schedule(Math.max(0, MIN_RETRY_MS - (Date.now() - lastAttemptAt)), new Error("Retrying live updates."));
        };
        const offline = () => {
            if (localAPIAvailableOffline()) return;
            close();
            if (active && enabled && !lifecycle.current.complete)
                publish(
                    "offline",
                    null,
                    new Error("You are offline. Live updates resume when the connection returns."),
                );
        };
        const online = () => {
            if (active && !stream && !lifecycle.current.complete) retryAction.current();
        };
        window.addEventListener("offline", offline);
        window.addEventListener("online", online);
        if (!enabled || !campaignId) publish(lifecycle.current.complete ? "complete" : "idle");
        else if (lifecycle.current.complete) publish("complete");
        else connect();
        return () => {
            active = false;
            close();
            retryAction.current = () => undefined;
            window.removeEventListener("offline", offline);
            window.removeEventListener("online", online);
        };
    }, [campaignId, enabled, queryClient, accessRevision, authRequired, run.data]);

    const current =
        state.campaignId === campaignId ? state : { campaignId, phase: "idle" as const, retryAt: null, error: null };
    return {
        isConnected: enabled && current.phase === "live",
        error: current.error,
        connectionState: current.phase,
        retryAt: current.retryAt,
        retry,
    };
}
