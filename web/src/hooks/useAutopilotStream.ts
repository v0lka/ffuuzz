import { useCallback, useEffect, useRef, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { API_BASE, apiFetch } from "@/api/client";
import { getAPIAccessRevision, useAPIAccessRevision, useAPIAuthRequired } from "@/api/access";
import { readAutopilotObservation } from "@/api/autopilot";
import { autopilotTerminal, type AutopilotObservation, type AutopilotSnapshot } from "@/types/autopilot";
import { autopilotKeys, mergeAutopilotSnapshot } from "./autopilot";
import { localAPIAvailableOffline } from "@/desktop";

export type AutopilotConnection = "idle" | "connecting" | "live" | "waiting" | "offline" | "auth-required" | "complete";
const MAX_EVENT = 4 * 1024 * 1024;
// Fetch streams use the same Authorization header as ordinary API reads and
// explicitly resume from a snapshot watermark, including after token changes.
export async function readAutopilotStream(
    response: Response,
    id: string,
    signal: AbortSignal,
    onFrame: (frame: AutopilotObservation) => void,
    onActivity: () => void,
): Promise<void> {
    if (!response.ok || !response.body || !response.headers.get("Content-Type")?.startsWith("text/event-stream"))
        throw new Error("Autopilot stream unavailable.");
    const reader = response.body.getReader(),
        decoder = new TextDecoder();
    let pending = "",
        data: string[] = [],
        name = "message",
        eventID = "",
        size = 0;
    const cancel = () => {
        void reader.cancel().catch(() => undefined);
    };
    signal.addEventListener("abort", cancel, { once: true });
    try {
        while (!signal.aborted) {
            const chunk = await reader.read();
            if (chunk.done) break;
            pending += decoder.decode(chunk.value, { stream: true });
            // A transport chunk may contain several legal events; bound each event after parsing.
            let end: number;
            while ((end = pending.indexOf("\n")) !== -1 && !signal.aborted) {
                const line = pending.slice(0, end).replace(/\r$/, "");
                pending = pending.slice(end + 1);
                size += line.length;
                if (size > MAX_EVENT) throw new Error("Autopilot stream frame is too large.");
                if (!line) {
                    if (data.length && (name === "snapshot" || name === "reset")) {
                        if (!/^(0|[1-9][0-9]*)$/.test(eventID)) throw new Error("Autopilot stream cursor is missing.");
                        const frame = readAutopilotObservation(JSON.parse(data.join("\n")), id, eventID);
                        if ((name === "reset") !== frame.reset)
                            throw new Error("Autopilot reset frame is inconsistent.");
                        onFrame(frame);
                        if (!signal.aborted) onActivity();
                    }
                    data = [];
                    name = "message";
                    eventID = "";
                    size = 0;
                } else if (line.startsWith("data:")) data.push(line.slice(5).replace(/^ /, ""));
                else if (line.startsWith("event:")) name = line.slice(6).trim();
                else if (line.startsWith("id:")) eventID = line.slice(3).trim();
                else if (line.startsWith(":")) onActivity();
            }
            // Count the current event plus its unfinished line, excluding a possible split CRLF.
            const unfinished = pending.length - (pending.endsWith("\r") ? 1 : 0);
            if (!signal.aborted && size + unfinished > MAX_EVENT)
                throw new Error("Autopilot stream frame is too large.");
        }
    } finally {
        signal.removeEventListener("abort", cancel);
        await reader.cancel().catch(() => undefined);
    }
}
export function useAutopilotStream(id: string, enabled: boolean) {
    const client = useQueryClient(),
        accessRevision = useAPIAccessRevision(),
        authRequired = useAPIAuthRequired();
    const [state, setState] = useState<{ id: string; phase: AutopilotConnection; updated: number | null }>({
        id,
        phase: "idle",
        updated: null,
    });
    const retryAction = useRef(() => {});
    const retry = useCallback(() => retryAction.current(), []);
    useEffect(() => {
        let active = true,
            failures = 0,
            connection: AbortController | null = null;
        let timer: ReturnType<typeof setTimeout> | undefined, watchdog: ReturnType<typeof setTimeout> | undefined;
        const publish = (phase: AutopilotConnection, updated?: number) => {
            if (active)
                setState((previous) => ({
                    id,
                    phase,
                    updated: updated ?? (previous.id === id ? previous.updated : null),
                }));
        };
        const close = () => {
            clearTimeout(timer);
            clearTimeout(watchdog);
            connection?.abort();
            connection = null;
        };
        const canConnect = (manual = false) => {
            if (!active || !enabled || !id) return false;
            if (
                !manual &&
                autopilotTerminal(client.getQueryData<AutopilotSnapshot>(autopilotKeys.snapshot(id))?.task.state)
            ) {
                publish("complete");
                return false;
            }
            if (authRequired) {
                publish("auth-required");
                return false;
            }
            if (!localAPIAvailableOffline() && navigator.onLine === false) {
                publish("offline");
                return false;
            }
            return true;
        };
        const schedule = () => {
            if (!canConnect()) return;
            publish("waiting");
            const ceiling = Math.min(30000, 1000 * 2 ** Math.min(failures++, 5));
            timer = setTimeout(connect, Math.max(1000, Math.round(ceiling * (0.5 + Math.random() * 0.5))));
        };
        const connect = async (manual = false) => {
            if (!canConnect(manual) || connection) return;
            const current = new AbortController();
            connection = current;
            publish("connecting");
            let firstFrameAt: number | undefined;
            const activity = () => {
                clearTimeout(watchdog);
                watchdog = setTimeout(() => current.abort(), 20000);
            };
            activity();
            try {
                const snapshot = client.getQueryData<AutopilotSnapshot>(autopilotKeys.snapshot(id));
                let cursor = snapshot?.watermark ?? 0;
                const response = await apiFetch(
                    `${API_BASE}/autopilot/tasks/${encodeURIComponent(id)}/stream?after=${cursor}`,
                    { signal: current.signal, headers: { Accept: "text/event-stream" } },
                );
                await readAutopilotStream(
                    response,
                    id,
                    current.signal,
                    (frame) => {
                        if (
                            !active ||
                            connection !== current ||
                            current.signal.aborted ||
                            getAPIAccessRevision() !== accessRevision
                        )
                            return;
                        const cached = client.getQueryData<AutopilotSnapshot>(autopilotKeys.snapshot(id));
                        // A backwards reset starts a new ordering baseline after a restore.
                        const rolledBack = frame.reset && frame.watermark < cursor;
                        cursor = frame.watermark;
                        const merged = rolledBack ? frame.snapshot : mergeAutopilotSnapshot(cached, frame.snapshot);
                        // Independent task/budget ordering can produce a combined snapshot.
                        if (merged !== cached) {
                            void client.cancelQueries(
                                { queryKey: autopilotKeys.snapshot(id), exact: true },
                                { revert: false },
                            );
                            client.setQueryData(autopilotKeys.snapshot(id), merged);
                        }
                        firstFrameAt ??= Date.now();
                        if (Date.now() - firstFrameAt >= 10000) failures = 0;
                        publish("live", Date.now());
                    },
                    activity,
                );
            } catch {
                /* Connection failure changes observation freshness, never task state. */
            } finally {
                if (connection === current) {
                    connection = null;
                    clearTimeout(watchdog);
                    if (active) schedule();
                }
            }
        };
        const offline = () => {
            if (localAPIAvailableOffline()) return;
            close();
            publish("offline");
        };
        const online = () => {
            if (canConnect() && !connection) {
                clearTimeout(timer);
                timer = setTimeout(connect, 1000);
            }
        };
        // An explicit refresh can probe a completed cursor for a restore reset once.
        retryAction.current = () => {
            if (!connection) {
                clearTimeout(timer);
                void connect(true);
            }
        };
        window.addEventListener("offline", offline);
        window.addEventListener("online", online);
        if (enabled) void connect();
        else publish("idle");
        return () => {
            active = false;
            close();
            retryAction.current = () => {};
            window.removeEventListener("offline", offline);
            window.removeEventListener("online", online);
        };
    }, [id, enabled, client, accessRevision, authRequired]);
    return {
        phase: state.id === id ? state.phase : ("idle" as AutopilotConnection),
        updated: state.id === id ? state.updated : null,
        retry,
    };
}
