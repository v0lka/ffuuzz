import { useEffect, useRef } from "react";
import { useQuery, useQueryClient, type QueryClient } from "@tanstack/react-query";
import { autopilotError, resumeAutopilotTask } from "@/api/autopilot";
import type { AutopilotCommandResult, AutopilotResumeRequest, AutopilotSnapshot } from "@/types/autopilot";
import { autopilotCommandRejected, autopilotKeys } from "./autopilot";

interface ResumeAttempt {
    body: AutopilotResumeRequest;
    phase: "sending" | "unknown" | "accepted" | "rejected";
    error?: string;
    result?: AutopilotCommandResult;
}
const flights = new WeakMap<QueryClient, Map<string, Promise<AutopilotCommandResult>>>();
export const sameResumeExecution = (left: AutopilotResumeRequest, right: AutopilotResumeRequest) =>
    left.instance_id === right.instance_id &&
    left.execution_revision === right.execution_revision &&
    left.start_ref === right.start_ref;
export function autopilotResumeRequest(snapshot?: AutopilotSnapshot): AutopilotResumeRequest | undefined {
    const execution = snapshot?.execution;
    if (
        !snapshot ||
        snapshot.stop_requested ||
        snapshot.task.state !== "running" ||
        execution?.state !== "paused" ||
        !execution.recovery
    )
        return;
    return {
        start_ref: execution.recovery.start_ref,
        instance_id: execution.instance_id,
        execution_revision: execution.revision,
        expected_revision: snapshot.task.revision,
    };
}

// Only public checkpoint fields survive navigation; reload reads them from the server.
export function useAutopilotResume(id: string) {
    const client = useQueryClient();
    const key = ["local-command", "autopilot", "resume", id] as const;
    const controller = useRef<AbortController | null>(null);
    const attempt = useQuery<ResumeAttempt | null>({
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
        [id],
    );
    const submit = (): Promise<AutopilotCommandResult> => {
        let pending = flights.get(client);
        if (!pending) {
            pending = new Map();
            flights.set(client, pending);
        }
        const existing = pending.get(id);
        if (existing) return existing;
        const snapshot = client.getQueryData<AutopilotSnapshot>(autopilotKeys.snapshot(id));
        if (!snapshot || snapshot.stop_requested || snapshot.task.state !== "running")
            return Promise.reject(new Error("Refresh the task before restoring execution."));
        const previous = client.getQueryData<ResumeAttempt | null>(key);
        // An uncertain acknowledgement always retains its original checkpoint and revision.
        const retryingUnknown = previous?.phase === "unknown" || previous?.phase === "sending";
        const body = retryingUnknown ? previous.body : autopilotResumeRequest(snapshot);
        if (!body) return Promise.reject(new Error("Recovery is not available for this task."));
        if (previous?.phase === "accepted" && previous.result && sameResumeExecution(previous.body, body))
            return Promise.resolve(previous.result);
        const frozen = { ...body };
        client.setQueryData(key, { body: frozen, phase: "sending" } satisfies ResumeAttempt);
        const cancellation = new AbortController();
        controller.current = cancellation;
        const request = resumeAutopilotTask(id, frozen, cancellation.signal)
            .then((result) => {
                client.setQueryData(key, { body: frozen, phase: "accepted", result } satisfies ResumeAttempt);
                return result;
            })
            .catch((error: unknown) => {
                const rejected = autopilotCommandRejected(error, retryingUnknown);
                const message = rejected
                    ? "Recovery was not accepted. Refresh the task before trying again."
                    : "Recovery acceptance is unknown. Retry the same recovery to check it.";
                client.setQueryData(key, {
                    body: frozen,
                    phase: rejected ? "rejected" : "unknown",
                    error: message,
                } satisfies ResumeAttempt);
                throw autopilotError(error);
            })
            .finally(() => {
                pending.delete(id);
                if (controller.current === cancellation) controller.current = null;
                void client.invalidateQueries({ queryKey: autopilotKeys.snapshot(id), exact: true });
            });
        pending.set(id, request);
        return request;
    };
    return {
        attempt: attempt.data,
        submit,
        pending: attempt.data?.phase === "sending",
        pause: () => controller.current?.abort(),
    };
}
