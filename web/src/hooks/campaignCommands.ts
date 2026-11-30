import { useEffect, useRef, useState } from "react";
import { useMutation, useQuery, useQueryClient, type QueryClient } from "@tanstack/react-query";
import { ApiClientError } from "@/api/client";
import * as campaigns from "@/api/campaigns";
import {
    getCampaignOperation,
    operationActive,
    readCampaignOperation,
    submitCampaignCommand,
    type CampaignCommand,
} from "@/api/campaignCommands";
import type { Operation } from "@/types/control-api.generated";
import { recordingKindErrorId } from "@/utils/recordingPurpose";
import { operationRead } from "@/api/operationTransport";

interface Attempt {
    key: string;
    runId?: string;
    receipt?: Operation;
    persistent: boolean;
}
// Repeat attempts are bound to their source run, independently of Start and Stop.
const attemptKey = (id: string, action: CampaignCommand, run?: string) =>
    ["local-command", "campaign", id, action, ...(action === "repeat" ? [run] : [])] as const;
const storageKey = (id: string, action: CampaignCommand, run?: string) =>
    `ffuuzz.campaign-command.v1:${encodeURIComponent(id)}:${action}${action === "repeat" ? `:${encodeURIComponent(run ?? "")}` : ""}`;
const locks = new WeakMap<QueryClient, Map<string, Promise<Operation>>>();
const MAX_POLLS = 150;
type ExecutionAttempt = { action: "start" | "repeat"; key: string; sourceRunId?: string };
const executionKey = (id: string) => ["local-command", "campaign-execution", id] as const;
const executionStorageKey = (id: string) => `ffuuzz.campaign-execution.v1:${encodeURIComponent(id)}`;
const activeCampaign = (status?: string) => status === "STARTING" || status === "RUNNING" || status === "STOPPING";

// Remember the latest execution command across navigation, including repeat preparation.
function executionAttempt(client: QueryClient, id: string): ExecutionAttempt | undefined {
    const cached = client.getQueryData<ExecutionAttempt>(executionKey(id));
    if (cached) return cached;
    try {
        const raw = sessionStorage.getItem(executionStorageKey(id));
        if (!raw) {
            const start = client.getQueryData<Attempt | null>(attemptKey(id, "start")) ?? loadAttempt(id, "start");
            return start ? { action: "start", key: start.key } : undefined;
        }
        if (raw.length > 512) return;
        const value: unknown = JSON.parse(raw);
        if (
            !value ||
            typeof value !== "object" ||
            !("action" in value) ||
            (value.action !== "start" && value.action !== "repeat") ||
            !("key" in value) ||
            typeof value.key !== "string" ||
            !/^[\x21-\x7e]{1,128}$/.test(value.key)
        )
            return;
        const sourceRunId =
            "sourceRunId" in value && typeof value.sourceRunId === "string" ? value.sourceRunId : undefined;
        if (value.action === "repeat" && (!sourceRunId || !/^[0-9a-f-]{36}$/i.test(sourceRunId))) return;
        return { action: value.action, key: value.key, ...(sourceRunId ? { sourceRunId } : {}) };
    } catch {
        return;
    }
}

function trackExecution(client: QueryClient, id: string, execution: ExecutionAttempt) {
    client.setQueryData(executionKey(id), execution);
    try {
        sessionStorage.setItem(executionStorageKey(id), JSON.stringify(execution));
    } catch {
        /* The in-memory identity remains available. */
    }
}

// A pending Start owns its reserved run; a cached previous run must never replace it.
async function runForStop(client: QueryClient, id: string, signal: AbortSignal): Promise<string> {
    const execution = executionAttempt(client, id);
    const detail = client.getQueryState<{ active_run_id?: string; status?: string }>(["campaigns", "detail", id]);
    if (execution) {
        const attempt =
            client.getQueryData<Attempt | null>(attemptKey(id, execution.action, execution.sourceRunId)) ??
            loadAttempt(id, execution.action, execution.sourceRunId);
        if (attempt?.key === execution.key) {
            let receipt = attempt.receipt;
            if (!receipt) {
                const pending = locks.get(client)?.get(storageKey(id, execution.action, execution.sourceRunId));
                if (pending) receipt = await pending;
                else
                    throw new ApiClientError(409, {
                        error: "START_RECEIPT_REQUIRED",
                        message: "Resolve the accepted Start before stopping it.",
                        request_id: "",
                    });
            }
            // A cancelled Stop must never continue after another command finally responds.
            signal.throwIfAborted();
            if (
                receipt?.run_id &&
                (operationActive(receipt) ||
                    (receipt.status === "COMPLETED" &&
                        (!detail?.data || detail.isInvalidated || !activeCampaign(detail.data.status))))
            )
                return receipt.run_id;
            if (operationActive(receipt))
                throw new ApiClientError(409, {
                    error: "START_RECEIPT_REQUIRED",
                    message: "Resolve the accepted Start before stopping it.",
                    request_id: "",
                });
        }
    }
    // Ordinary Stop keeps the known active identity without borrowing a data connection.
    signal.throwIfAborted();
    const current =
        detail?.data && !detail.isInvalidated && activeCampaign(detail.data.status)
            ? detail.data
            : await campaigns.getCampaign(id, signal);
    if (!activeCampaign(current.status) || !current.active_run_id) throw new Error("This campaign has no active run.");
    return current.active_run_id;
}

// Store only command identity and a projected receipt, never configuration or results.
function loadAttempt(id: string, action: CampaignCommand, run?: string): Attempt | null {
    try {
        const raw = sessionStorage.getItem(storageKey(id, action, run));
        if (!raw || raw.length > 4096) return null;
        const value: unknown = JSON.parse(raw);
        if (
            !value ||
            typeof value !== "object" ||
            !("key" in value) ||
            typeof value.key !== "string" ||
            !/^[\x21-\x7e]{1,128}$/.test(value.key)
        )
            return null;
        const receipt =
            "receipt" in value && value.receipt !== undefined
                ? readCampaignOperation(value.receipt, id, action)
                : undefined;
        const runId =
            "runId" in value && typeof value.runId === "string" && /^[0-9a-f-]{36}$/i.test(value.runId)
                ? value.runId
                : undefined;
        return { key: value.key, ...(runId ? { runId } : {}), ...(receipt ? { receipt } : {}), persistent: true };
    } catch {
        return null;
    }
}
function saveAttempt(id: string, action: CampaignCommand, value: Omit<Attempt, "persistent">, run?: string): Attempt {
    try {
        sessionStorage.setItem(storageKey(id, action, run), JSON.stringify(value));
        return { ...value, persistent: true };
    } catch {
        return { ...value, persistent: false };
    }
}
function newKey() {
    const bytes = crypto.getRandomValues(new Uint8Array(16));
    return "ffuuzz-" + Array.from(bytes, (byte) => byte.toString(16).padStart(2, "0")).join("");
}

// Public messages never interpolate server diagnostics or result payloads.
export function campaignCommandErrorMessage(code?: string) {
    const messages: Record<string, string> = {
        NOT_FOUND: "The campaign no longer exists.",
        ALREADY_RUNNING: "The campaign is already starting or running. Check its current status.",
        NOT_RUNNING: "The campaign is no longer running. Check its current status.",
        INVALID_STATE: "The campaign state does not allow this command. Refresh its current status.",
        ML_PAUSED: "ML is paused. Disable saved ML settings before starting.",
        RECORDING_KIND_REQUIRED:
            "Choose a replay purpose for the unclassified recordings selected by this campaign before starting.",
        NO_RECORDINGS: "Select at least one recording before starting the campaign.",
        IDEMPOTENCY_CONFLICT:
            "The saved attempt conflicts with a different command. Keep this attempt and check the campaign before continuing.",
        INVALID_REQUEST_KEY: "The server rejected this attempt's identity. Check the campaign before continuing.",
        RESOURCE_LIMIT: "The server cannot accept more work right now.",
        UNAUTHORIZED: "API access is required to observe or submit this command.",
        LLM_DISABLED: "The configured LLM provider is disabled. Review the campaign and server settings.",
        START_FAILED: "Startup preparation failed. Review the campaign and server settings before retrying.",
        START_RECEIPT_REQUIRED:
            "The Start receipt is unavailable. Retry the same Start attempt to resolve acceptance before stopping it.",
        RUN_INPUTS_UNAVAILABLE: "The saved inputs are unavailable, expired or deleted. This run cannot be repeated.",
        INCOMPATIBLE_RUN: "This saved run is incompatible with the current application version.",
        INVALID_CONFIG: "The saved configuration cannot be used. Review the run and server settings.",
    };
    return code && Object.prototype.hasOwnProperty.call(messages, code)
        ? messages[code]!
        : "The command could not be completed. Review the campaign and server settings.";
}

export function useCampaignCommand(action: CampaignCommand, campaignId?: string, sourceRunId?: string) {
    const client = useQueryClient();
    const submissions = useRef(new Set<AbortController>());
    // Each hook cancels only waits it started; accepted server execution is independent.
    useEffect(
        () => () => {
            for (const controller of submissions.current) controller.abort();
            submissions.current.clear();
        },
        [client, action, campaignId, sourceRunId],
    );
    const [submittedId, setSubmittedId] = useState("");
    const id = campaignId ?? submittedId;
    const attempt = useQuery({
        queryKey: attemptKey(id, action, sourceRunId),
        queryFn: () => loadAttempt(id, action, sourceRunId),
        initialData: () => (id ? loadAttempt(id, action, sourceRunId) : null),
        enabled: false,
        staleTime: Infinity,
        gcTime: Infinity,
    });
    const save = (target: string, value: Omit<Attempt, "persistent">) => {
        const saved = saveAttempt(target, action, value, sourceRunId);
        client.setQueryData(attemptKey(target, action, sourceRunId), saved);
        return saved;
    };
    const refresh = (terminal: boolean) => {
        // This prefix includes campaign lists, detail, statistics and every run page.
        // Terminal receipts replace older in-flight observations with a fresh read.
        void client.invalidateQueries({ queryKey: ["campaigns"] }, { cancelRefetch: terminal });
        void client.invalidateQueries({ queryKey: ["dashboard", "summary"] }, { cancelRefetch: terminal });
    };

    const mutation = useMutation({
        retry: false,
        mutationFn: (target: string): Promise<Operation> => {
            setSubmittedId(target);
            if (campaignId && target !== campaignId)
                return Promise.reject(new Error("Campaign command identity changed."));
            if (action === "repeat" && !sourceRunId) return Promise.reject(new Error("A source run is required."));
            let pending = locks.get(client);
            if (!pending) {
                pending = new Map();
                locks.set(client, pending);
            }
            const lockId = storageKey(target, action, sourceRunId);
            const existing = pending.get(lockId);
            if (existing) return existing;
            const previous =
                client.getQueryData<Attempt | null>(attemptKey(target, action, sourceRunId)) ??
                loadAttempt(target, action, sourceRunId);
            if (previous?.receipt && operationActive(previous.receipt)) return Promise.resolve(previous.receipt);
            // Only an explicitly new command after a terminal receipt gets a fresh key.
            const key = previous && !previous.receipt ? previous.key : newKey();
            save(target, { key });
            if (action !== "stop")
                trackExecution(client, target, { action, key, ...(sourceRunId ? { sourceRunId } : {}) });
            let stopRunId = previous && !previous.receipt ? previous.runId : undefined;
            // Persist the run before sending Stop; retries retain it across reloads and restarts.
            const stop = async (target: string, key: string, signal: AbortSignal) => {
                if (!stopRunId) {
                    stopRunId = await runForStop(client, target, signal);
                    signal.throwIfAborted();
                    save(target, { key, runId: stopRunId });
                }
                return campaigns.stopCampaign(target, stopRunId, signal);
            };
            const command =
                action === "repeat"
                    ? (target: string, key: string, signal: AbortSignal) =>
                          submitCampaignCommand(target, action, key, sourceRunId, signal)
                    : action === "start"
                      ? campaigns.startCampaign
                      : stop;
            const controller = new AbortController();
            submissions.current.add(controller);
            // The same deadline includes Stop preflight, shared-command waiting and POST/JSON.
            const request = operationRead((signal) => command(target, key, signal), controller.signal)
                .then((receipt) => {
                    save(target, { key, receipt, ...(stopRunId ? { runId: stopRunId } : {}) });
                    return receipt;
                })
                .catch((error: unknown) => {
                    if (error instanceof ApiClientError) {
                        const code = /^[A-Z][A-Z0-9_]{0,63}$/.test(error.code) ? error.code : "COMMAND_ERROR";
                        if (action === "repeat" && (code === "RUN_INPUTS_UNAVAILABLE" || code === "ALREADY_RUNNING"))
                            refresh(true);
                        const requestId = /^[A-Za-z0-9_-]{1,80}$/.test(error.requestId) ? error.requestId : "";
                        const recordingId =
                            code === "RECORDING_KIND_REQUIRED" ? recordingKindErrorId(error.message) : undefined;
                        throw new ApiClientError(error.status, {
                            error: code,
                            message:
                                campaignCommandErrorMessage(code) + (recordingId ? ` Recording: ${recordingId}.` : ""),
                            request_id: requestId,
                        });
                    }
                    throw new Error(
                        "Acceptance is unknown because the command receipt could not be read. Retry this same attempt to check acceptance.",
                    );
                })
                .finally(() => {
                    submissions.current.delete(controller);
                    pending.delete(lockId);
                });
            pending.set(lockId, request);
            return request;
        },
    });

    const receiptId = attempt.data?.receipt?.id;
    const polls = useRef({ id: "", count: 0 });
    if (polls.current.id !== receiptId) polls.current = { id: receiptId ?? "", count: 0 };
    const observed = useQuery({
        queryKey: ["campaignOperation", id, action === "repeat" ? `${action}:${sourceRunId}` : action, receiptId],
        queryFn: ({ signal }) => {
            polls.current.count++;
            return getCampaignOperation(id, action, receiptId!, signal);
        },
        enabled: !!receiptId && operationActive(attempt.data?.receipt),
        retry: false,
        refetchOnWindowFocus: false,
        refetchOnReconnect: false,
        refetchIntervalInBackground: false,
        refetchInterval: (query) =>
            !query.state.error &&
            polls.current.count < MAX_POLLS &&
            operationActive(query.state.data ?? attempt.data?.receipt)
                ? 2000
                : false,
    });
    const receipt = observed.data?.id === receiptId ? observed.data : attempt.data?.receipt;
    const lastSaved = useRef<Operation | undefined>(undefined);
    useEffect(() => {
        if (
            observed.data &&
            attempt.data &&
            observed.data.id === attempt.data.receipt?.id &&
            observed.data !== lastSaved.current
        ) {
            lastSaved.current = observed.data;
            save(id, {
                key: attempt.data.key,
                receipt: observed.data,
                ...(attempt.data.runId ? { runId: attempt.data.runId } : {}),
            });
        }
    }, [observed.data, id, action, sourceRunId, attempt.data]);
    const refreshed = useRef("");
    useEffect(() => {
        if (!receipt) return;
        const stage = `${id}:${receipt.id}:${operationActive(receipt) ? "accepted" : "terminal"}`;
        if (refreshed.current !== stage) {
            refreshed.current = stage;
            refresh(!operationActive(receipt));
        }
    }, [receipt, id]);

    return {
        ...mutation,
        receipt,
        attempt: attempt.data,
        isPending: mutation.isPending || operationActive(receipt),
        isSubmitting: mutation.isPending,
        isUnresolved: !!attempt.data && (!receipt || operationActive(receipt)),
        observationError: observed.error,
        observationPaused: operationActive(receipt) && polls.current.count >= MAX_POLLS,
        isObserving: observed.isFetching,
        cancelSubmission: () => {
            for (const controller of submissions.current) controller.abort();
        },
        resume: () => {
            polls.current.count = 0;
            void observed.refetch({ cancelRefetch: false });
        },
    };
}
