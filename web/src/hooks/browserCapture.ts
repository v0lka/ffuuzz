import { isUUID } from "@/utils/id";
import { useEffect } from "react";
import { useQuery, useQueryClient, type QueryClient } from "@tanstack/react-query";
import { getAPIAccessRevision, isAPIAuthRequired } from "@/api/access";
import { ApiClientError } from "@/api/client";
import {
    getBrowserAvailability,
    getBrowserCapture,
    getBrowserCaptureRecordings,
    getBrowserCaptures,
    startBrowserCapture,
    stopBrowserCapture,
} from "@/api/browserCapture";
import {
    browserCaptureActive,
    type BrowserCaptureConfig,
    type BrowserCapturePage,
    type BrowserCaptureSession,
} from "@/types/browserCapture";
import { browserCommandMessage, browserRejectedStartMessage, isMissingBrowserCapture } from "@/utils/browserCapture";
import { trafficActivityKey } from "./trafficActivity";

export const browserCaptureKeys = {
    history: ["browser-capture", "history"] as const,
    detail: (id: string) => ["browser-capture", "session", id] as const,
    command: ["local-command", "browser-capture"] as const,
};
export const BROWSER_CAPTURE_PAGE_SIZE = 10;
export const useBrowserAvailability = (enabled: boolean) =>
    useQuery({
        queryKey: ["browser-capture", "availability"],
        queryFn: ({ signal }) => getBrowserAvailability(signal),
        enabled,
        retry: false,
        refetchOnWindowFocus: false,
    });
export const useBrowserCaptureHistory = (offset: number, enabled: boolean) =>
    useQuery({
        queryKey: [...browserCaptureKeys.history, offset],
        queryFn: ({ signal }) => getBrowserCaptures(offset, BROWSER_CAPTURE_PAGE_SIZE, signal),
        enabled,
        retry: false,
        refetchOnWindowFocus: false,
    });
export const useBrowserCaptureSession = (id: string, enabled = true) =>
    useQuery({
        queryKey: browserCaptureKeys.detail(id),
        queryFn: ({ signal }) => getBrowserCapture(id, signal),
        enabled: enabled && isUUID(id),
        retry: false,
        refetchInterval: (query) => (!query.state.error && browserCaptureActive(query.state.data) ? 2000 : false),
        refetchOnWindowFocus: false,
        refetchOnReconnect: false,
    });
export const useBrowserCaptureRecordings = (id: string, offset: number, active: boolean, enabled: boolean) =>
    useQuery({
        queryKey: ["browser-capture", "recordings", id, offset],
        queryFn: ({ signal }) => getBrowserCaptureRecordings(id, offset, BROWSER_CAPTURE_PAGE_SIZE, signal),
        enabled: enabled && isUUID(id),
        retry: false,
        refetchInterval: (query) => (active && !query.state.error ? 3000 : false),
        refetchOnWindowFocus: false,
        refetchOnReconnect: false,
    });

export interface BrowserCaptureAttempt {
    id: string;
    command: "start" | "stop";
    phase: "sending" | "unknown" | "accepted" | "rejected";
    persistent: boolean;
    message?: string;
    unresolvedStart?: boolean;
}
const storageKey = "ffuuzz.browser-capture.command.v1";
interface CommandMemory {
    request?: BrowserCaptureConfig;
    flight?: Promise<BrowserCaptureSession>;
    flightID?: string;
    flightCommand?: "start" | "stop";
}
const memory = new WeakMap<QueryClient, CommandMemory>();

// Persist only ownership, never target URLs, scope or request data.
function load(): BrowserCaptureAttempt | null {
    try {
        const raw = sessionStorage.getItem(storageKey);
        if (!raw || raw.length > 512) return null;
        const value = JSON.parse(raw);
        if (
            !value ||
            !isUUID(value.id) ||
            !["start", "stop"].includes(value.command) ||
            !["unknown", "accepted", "rejected"].includes(value.phase)
        )
            return null;
        const unresolvedStart = value.command === "stop" && value.phase === "unknown" && value.unresolvedStart === true;
        return { id: value.id, command: value.command, phase: value.phase, persistent: true, unresolvedStart };
    } catch {
        return null;
    }
}
function save(client: QueryClient, value: Omit<BrowserCaptureAttempt, "persistent">) {
    const phase = value.phase === "sending" ? "unknown" : value.phase;
    const unresolvedStart = value.command === "stop" && phase === "unknown" && value.unresolvedStart === true;
    let persistent = false;
    try {
        sessionStorage.setItem(
            storageKey,
            JSON.stringify({
                id: value.id,
                command: value.command,
                phase,
                ...(unresolvedStart ? { unresolvedStart } : {}),
            }),
        );
        persistent = true;
    } catch {
        /* Retain ownership in memory. */
    }
    const attempt = { ...value, persistent, unresolvedStart };
    client.setQueryData(browserCaptureKeys.command, attempt);
    return attempt;
}

export function useBrowserCaptureAttempt() {
    return useQuery({
        queryKey: browserCaptureKeys.command,
        queryFn: load,
        initialData: load,
        enabled: false,
        staleTime: Infinity,
        gcTime: Infinity,
    }).data;
}

// Navigation may stop observation; it never aborts or resubmits a browser command.
export function useBrowserCaptureCommands() {
    const client = useQueryClient();
    const attempt = useBrowserCaptureAttempt();
    const current = () => client.getQueryData<BrowserCaptureAttempt | null>(browserCaptureKeys.command);
    const cache = () => {
        let value = memory.get(client);
        if (!value) {
            value = {};
            memory.set(client, value);
        }
        return value;
    };
    const submit = (id: string, command: "start" | "stop", request?: BrowserCaptureConfig) => {
        const state = cache();
        if (state.flight)
            return state.flightID === id && state.flightCommand === command
                ? state.flight
                : Promise.reject(
                      new Error("Wait for the current command acknowledgement before submitting another command."),
                  );
        const previous = current();
        const previousStart = previous?.id === id && previous.command === "start" && previous.phase === "unknown";
        // Stop owns the same session while retaining the unresolved Start underneath it.
        const unresolvedStart =
            command === "stop" && previous?.id === id && (previousStart || previous.unresolvedStart === true);
        const startedAt = getAPIAccessRevision();
        save(client, { id, command, phase: "sending", unresolvedStart });
        const promise = (command === "start" ? startBrowserCapture(request!) : stopBrowserCapture(id))
            .then(async (session) => {
                const queryKey = browserCaptureKeys.detail(id);
                const detail = { queryKey, exact: true };
                // Keep the receipt across reauthentication and publish details only for its own access context.
                if (startedAt === getAPIAccessRevision() && !isAPIAuthRequired()) {
                    await client.cancelQueries(detail);
                    if (startedAt === getAPIAccessRevision()) client.setQueryData(queryKey, session);
                }
                save(client, { id, command, phase: "accepted" });
                if (startedAt !== getAPIAccessRevision() && !isAPIAuthRequired()) {
                    // An authorized read already underway may have started before this receipt was durable.
                    const revision = getAPIAccessRevision();
                    const observed = client.getQueryCache().find(detail);
                    const refresh = () => {
                        if (revision === getAPIAccessRevision() && !isAPIAuthRequired()) {
                            return client.invalidateQueries(detail, { cancelRefetch: false });
                        }
                    };
                    if (observed?.state.fetchStatus === "fetching" && observed.promise)
                        void observed.promise.then(refresh, refresh);
                    else void refresh();
                }
                void client.invalidateQueries({ queryKey: browserCaptureKeys.history });
                void client.invalidateQueries({ queryKey: trafficActivityKey });
                void client.invalidateQueries({ queryKey: ["recordings"] });
                return session;
            })
            .catch((error: unknown) => {
                // A missing session leaves the original Start eligible for an explicit retry.
                if (unresolvedStart && isMissingBrowserCapture(error)) {
                    save(client, { id, command: "start", phase: "unknown", message: browserCommandMessage(error) });
                } else {
                    // An auth denial on a retry cannot settle the previous request.
                    const rejected =
                        command === "start" &&
                        error instanceof ApiClientError &&
                        ([400, 409, 413, 422].includes(error.status) ||
                            (!previousStart && [401, 403].includes(error.status)));
                    save(client, {
                        id,
                        command,
                        phase: rejected ? "rejected" : "unknown",
                        unresolvedStart,
                        message: rejected ? browserRejectedStartMessage(error) : browserCommandMessage(error),
                    });
                    if (rejected) void client.invalidateQueries({ queryKey: browserCaptureKeys.history });
                }
                void client.invalidateQueries({ queryKey: browserCaptureKeys.detail(id) });
                throw error;
            })
            .finally(() => {
                state.flight = undefined;
            });
        state.flight = promise;
        state.flightID = id;
        state.flightCommand = command;
        return promise;
    };
    return {
        attempt,
        hasDraft: !!memory.get(client)?.request && memory.get(client)?.request?.id === attempt?.id,
        forgetMissingReceipt: async () => {
            const attempt = current();
            const state = memory.get(client);
            if (!attempt || attempt.phase !== "accepted" || state?.flight || isAPIAuthRequired()) return false;
            const queryKey = browserCaptureKeys.detail(attempt.id);
            const missing = () => {
                const observation = client.getQueryState(queryKey);
                return observation?.fetchStatus === "idle" && isMissingBrowserCapture(observation.error);
            };
            if (!missing()) return false;
            const revision = getAPIAccessRevision();
            const history = { queryKey: browserCaptureKeys.history };
            await client.cancelQueries(history);
            if (revision !== getAPIAccessRevision() || current() !== attempt || !missing()) return false;

            // A confirmed missing identity supersedes only its own cached details and history row.
            client.removeQueries({ queryKey, exact: true });
            client.setQueriesData<BrowserCapturePage<BrowserCaptureSession>>(
                history,
                (page) =>
                    page && {
                        ...page,
                        items: page.items.filter((row) => row.id !== attempt.id),
                    },
            );
            if (state?.request?.id === attempt.id) state.request = undefined;
            try {
                sessionStorage.removeItem(storageKey);
            } catch {
                /* Clear current-tab ownership below. */
            }
            client.setQueryData(browserCaptureKeys.command, null);
            void client.invalidateQueries(history);
            return true;
        },
        start: (draft: Omit<BrowserCaptureConfig, "id">) => {
            const state = cache();
            if (state.flight)
                return state.flightCommand === "start"
                    ? state.flight
                    : Promise.reject(new Error("Wait for the Stop acknowledgement before starting another recording."));
            const previous = current();
            const previousSession = previous
                ? client.getQueryData<BrowserCaptureSession>(browserCaptureKeys.detail(previous.id))
                : undefined;
            if (
                previous &&
                (previous.phase === "sending" ||
                    previous.phase === "unknown" ||
                    (previous.phase === "accepted" && !previousSession) ||
                    browserCaptureActive(previousSession))
            )
                return Promise.reject(new Error("Resolve the existing browser session before starting another."));
            const request = {
                id: crypto.randomUUID(),
                target_url: draft.target_url,
                allowed_origins: [...draft.allowed_origins],
            };
            state.request = request;
            return submit(request.id, "start", request);
        },
        retryStart: (restored?: Omit<BrowserCaptureConfig, "id">) => {
            const state = cache(),
                attempt = current();
            if (!attempt || attempt.command !== "start" || attempt.phase !== "unknown")
                return Promise.reject(new Error("Check the existing browser command before retrying Start."));
            // After reload, explicitly restored settings still use the original identity.
            if (state.request?.id !== attempt.id && restored)
                state.request = {
                    id: attempt.id,
                    target_url: restored.target_url,
                    allowed_origins: [...restored.allowed_origins],
                };
            if (state.request?.id !== attempt.id)
                return Promise.reject(
                    new Error(
                        "The original settings are no longer in memory. Check this session by ID; reloading never starts a browser automatically.",
                    ),
                );
            return submit(attempt.id, "start", state.request);
        },
        stop: (id: string) => {
            const attempt = current();
            if (
                attempt &&
                attempt.id !== id &&
                attempt.phase !== "rejected" &&
                (attempt.phase !== "accepted" ||
                    browserCaptureActive(client.getQueryData(browserCaptureKeys.detail(attempt.id))))
            )
                return Promise.reject(
                    new Error("Resolve the other owned browser command before stopping this session."),
                );
            if (!isUUID(id)) return Promise.reject(new Error("Choose a valid browser session."));
            return submit(id, "stop");
        },
    };
}

// A saved server snapshot can settle an uncertain receipt; reads never launch work.
export function useReconcileBrowserCapture(session?: BrowserCaptureSession) {
    const client = useQueryClient();
    useEffect(() => {
        const attempt = client.getQueryData<BrowserCaptureAttempt | null>(browserCaptureKeys.command);
        if (!session || !attempt || attempt.id !== session.id || attempt.phase !== "unknown") return;
        if (attempt.command === "start" || !["starting", "running"].includes(session.status))
            save(client, { ...attempt, phase: "accepted", message: undefined });
    }, [client, session]);
}
