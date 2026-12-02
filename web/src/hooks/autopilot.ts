import { readPollInterval } from "@/hooks/polling";
import { useEffect, useRef } from "react";
import { useQuery, useQueryClient, type QueryClient } from "@tanstack/react-query";
import { ApiClientError } from "@/api/client";
import { autopilotError, getAutopilotSnapshot, listAutopilotTasks, submitAutopilotCommand } from "@/api/autopilot";
import {
    autopilotTerminal,
    type AutopilotCommand,
    type AutopilotCommandResult,
    type AutopilotSnapshot,
} from "@/types/autopilot";

export const autopilotKeys = {
    all: ["autopilot"] as const,
    list: (offset: number) => ["autopilot", "list", offset] as const,
    snapshot: (id: string) => ["autopilot", "snapshot", id] as const,
};
// A late read cannot restore a previous plan, clear Stop or revive a terminal task.
export function mergeAutopilotSnapshot(
    current: AutopilotSnapshot | undefined,
    incoming: AutopilotSnapshot,
): AutopilotSnapshot {
    if (!current || current.task.id !== incoming.task.id) return incoming;
    const keepTask =
        incoming.task.revision < current.task.revision ||
        incoming.watermark < current.watermark ||
        (autopilotTerminal(current.task.state) && !autopilotTerminal(incoming.task.state)) ||
        (current.stop_requested && !incoming.stop_requested);
    const base = keepTask ? current : incoming;
    // Runtime progress has its own revision, independent of task and journal writes.
    const previousExecution = current.execution,
        nextExecution = incoming.execution;
    const execution = !previousExecution
        ? keepTask
            ? undefined
            : nextExecution
        : !nextExecution
          ? previousExecution
          : previousExecution.instance_id === nextExecution.instance_id
            ? nextExecution.revision > previousExecution.revision
                ? nextExecution
                : previousExecution
            : keepTask
              ? previousExecution
              : nextExecution;
    // Budget settlement can lower reserved usage without changing task revision or its journal.
    const budget = incoming.budget_revision > current.budget_revision ? incoming : current;
    const stop = current.stop_requested || incoming.stop_requested;
    const { target_attempts, model_calls, input_tokens, output_tokens } = budget.task.usage;
    if (
        base.execution === execution &&
        base.budget_revision === budget.budget_revision &&
        base.stop_requested === stop &&
        base.task.usage.target_attempts === target_attempts &&
        base.task.usage.model_calls === model_calls &&
        base.task.usage.input_tokens === input_tokens &&
        base.task.usage.output_tokens === output_tokens
    )
        return base;
    // Launch and replan counts belong to the selected task document, not the budget row.
    return {
        ...base,
        ...(execution ? { execution } : {}),
        budget_revision: budget.budget_revision,
        stop_requested: stop,
        task: {
            ...base.task,
            usage: { ...base.task.usage, target_attempts, model_calls, input_tokens, output_tokens },
        },
    };
}
export function useAutopilotTasks(offset: number) {
    return useQuery({
        queryKey: autopilotKeys.list(offset),
        queryFn: ({ signal }) => listAutopilotTasks(offset, signal),
        retry: false,
        refetchInterval: (query) => readPollInterval(query, 10000),
    });
}
export function useAutopilotSnapshot(id: string) {
    const client = useQueryClient();
    return useQuery({
        queryKey: autopilotKeys.snapshot(id),
        queryFn: async ({ signal }) => {
            const read = await getAutopilotSnapshot(id, signal);
            return mergeAutopilotSnapshot(client.getQueryData(autopilotKeys.snapshot(id)), read);
        },
        enabled: !!id,
        retry: false,
        refetchOnReconnect: true,
        refetchInterval: (query) => readPollInterval(query, 10000),
        gcTime: 300000,
    });
}

export type AutopilotCommandReceipt = Pick<AutopilotCommandResult, "accepted" | "journaled"> & {
    receipt?: Pick<NonNullable<AutopilotCommandResult["receipt"]>, "task_id">;
    turn?: Pick<NonNullable<AutopilotCommandResult["turn"]>, "id">;
};
interface CommandAttempt {
    key: string;
    body: unknown;
    phase: "sending" | "unknown" | "accepted" | "rejected";
    result?: AutopilotCommandReceipt;
    error?: string;
}
// A 401 rejects this delivery; an earlier delivery can still be accepted.
export function autopilotCommandRejected(error: unknown, retryingUnknown: boolean): boolean {
    return (
        error instanceof ApiClientError &&
        error.status >= 400 &&
        error.status < 500 &&
        error.status !== 408 &&
        error.status !== 499 &&
        (error.status !== 401 || !retryingUnknown)
    );
}
export function canBeginNewPlanningAttempt(
    snapshot: AutopilotSnapshot | undefined,
    result: AutopilotCommandReceipt | undefined,
): boolean {
    const turn = snapshot?.turns.find((row) => row.id === result?.turn?.id);
    return (
        !!snapshot &&
        !!turn &&
        ["completed", "failed", "interrupted", "waiting_user"].includes(turn.status) &&
        ["planning", "ready"].includes(snapshot.task.state) &&
        !snapshot.stop_requested &&
        snapshot.task.started_at.startsWith("0001-") &&
        !!snapshot.task.constraints_ref &&
        snapshot.task.input_refs.length > 0 &&
        !snapshot.turns.some((row) => ["accepted", "reserved", "running"].includes(row.status))
    );
}

export function canFinishAutopilotStop(snapshot: AutopilotSnapshot | undefined): boolean {
    return (
        !!snapshot?.stop_requested && !autopilotTerminal(snapshot.task.state) && snapshot.execution?.state !== "running"
    );
}

const flights = new WeakMap<QueryClient, Map<string, Promise<AutopilotCommandReceipt>>>();
// Only bounded in-memory query data retains the frozen request and its key.
// Navigation and reconnect observe work; they never submit an attempt.
export function useAutopilotCommand(action: AutopilotCommand, id = "", question = "") {
    const client = useQueryClient();
    const key = ["local-command", "autopilot", "command", id, action, question] as const;
    const lock = JSON.stringify(key);
    const controller = useRef<AbortController | null>(null);
    const attempt = useQuery<CommandAttempt | null>({
        queryKey: key,
        queryFn: () => null,
        enabled: false,
        initialData: null,
        staleTime: Infinity,
        gcTime: 300000,
    });
    useEffect(
        () => () => {
            controller.current?.abort();
            controller.current = null;
        },
        [id, action, question],
    );
    const submit = (body?: unknown, finishStopping = false): Promise<AutopilotCommandReceipt> => {
        const old = client.getQueryData<CommandAttempt | null>(key);
        if (
            finishStopping &&
            (action !== "stop" ||
                old?.phase === "sending" ||
                old?.phase === "unknown" ||
                !canFinishAutopilotStop(client.getQueryData(autopilotKeys.snapshot(id))))
        ) {
            return Promise.reject(new Error("Stop finalization is unavailable for the observed task state."));
        }
        let pending = flights.get(client);
        if (!pending) {
            pending = new Map();
            flights.set(client, pending);
        }
        const existing = pending.get(lock);
        if (existing) return existing;
        if (
            !finishStopping &&
            old?.phase === "accepted" &&
            old.result &&
            JSON.stringify(old.body) === JSON.stringify(body)
        )
            return Promise.resolve(old.result);
        // Redeliver Stop with its known key. A task-scoped UUIDv8 survives a reload without storing a request key.
        const retryingUnknown = old?.phase === "unknown" || old?.phase === "sending";
        const frozen: CommandAttempt = retryingUnknown
            ? { ...old, phase: "sending", error: undefined }
            : {
                  key: finishStopping ? (old?.key ?? `${id.slice(0, 14)}8${id.slice(15)}`) : crypto.randomUUID(),
                  body: body === undefined ? undefined : JSON.parse(JSON.stringify(body)),
                  phase: "sending",
              };
        client.setQueryData(key, frozen);
        const cancellation = new AbortController();
        controller.current = cancellation;
        const request = submitAutopilotCommand(
            action,
            id,
            frozen.key,
            frozen.body,
            cancellation.signal,
            action === "continue" ? question : undefined,
        )
            .then(({ accepted, journaled, receipt, turn }) => {
                // Only receipt metadata survives reauthentication; turn content belongs to the snapshot.
                const result = {
                    accepted,
                    journaled,
                    ...(receipt ? { receipt: { task_id: receipt.task_id } } : {}),
                    ...(turn ? { turn: { id: turn.id } } : {}),
                };
                client.setQueryData(key, { ...frozen, phase: "accepted", result } satisfies CommandAttempt);
                void client.invalidateQueries({ queryKey: ["autopilot", "list"] });
                if (id) void client.invalidateQueries({ queryKey: autopilotKeys.snapshot(id), exact: true });
                return result;
            })
            .catch((error: unknown) => {
                // A server-side 5xx can follow a committed write. Retain its key too.
                const rejected = autopilotCommandRejected(error, retryingUnknown);
                client.setQueryData(key, {
                    ...frozen,
                    phase: rejected ? "rejected" : "unknown",
                    error: autopilotError(error).message,
                } satisfies CommandAttempt);
                throw autopilotError(error);
            })
            .finally(() => {
                pending.delete(lock);
                if (controller.current === cancellation) controller.current = null;
            });
        pending.set(lock, request);
        return request;
    };
    const newPlanningAttempt = (): Promise<AutopilotCommandReceipt> => {
        const current = client.getQueryData<CommandAttempt | null>(key);
        const snapshot = client.getQueryData<AutopilotSnapshot>(autopilotKeys.snapshot(id));
        // A stale callback cannot discard a newer attempt, especially one whose
        // acceptance is unknown. Only this exact settled Plan may be replaced.
        if (
            action !== "plan" ||
            current?.phase !== "accepted" ||
            current.key !== attempt.data?.key ||
            flights.get(client)?.has(lock) ||
            !canBeginNewPlanningAttempt(snapshot, current.result)
        ) {
            return Promise.reject(
                new Error("A finished planning interaction must be observed before starting another attempt."),
            );
        }
        client.setQueryData(key, null);
        return submit();
    };
    const newCreationDraft = (): boolean => {
        const current = client.getQueryData<CommandAttempt | null>(key);
        if (
            action !== "create" ||
            current?.phase !== "accepted" ||
            current.key !== attempt.data?.key ||
            flights.get(client)?.has(lock)
        )
            return false;
        client.setQueryData(key, null);
        return true;
    };
    return {
        attempt: attempt.data,
        pending: attempt.data?.phase === "sending",
        unknown: attempt.data?.phase === "unknown",
        submit: (body?: unknown) => submit(body),
        newPlanningAttempt,
        newCreationDraft,
        retry: () => submit(),
        finishStopping: () => submit(undefined, true),
        pause: () => controller.current?.abort(),
        clear: () => {
            if (attempt.data?.phase === "accepted" || attempt.data?.phase === "rejected")
                client.setQueryData(key, null);
        },
    };
}
