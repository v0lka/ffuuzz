import { API_BASE, ApiClientError, apiFetch, get, parseApiErrorResponse } from "./client";
import { assertCurrentAPIAccess, getAPIAccessRevision } from "./access";
import { operationRead } from "./operationTransport";
import { downloadBlob } from "@/utils/download";
import { boolean, decoder, integer, object, oneOf, optional, refine, text, timestamp, type Check } from "./validation";
import type {
    AutopilotAttempt,
    AutopilotCommand,
    AutopilotCommandResult,
    AutopilotEvent,
    AutopilotManifest,
    AutopilotObservation,
    AutopilotReport,
    AutopilotResumeRequest,
    AutopilotSnapshot,
    AutopilotTask,
} from "@/types/autopilot";

export const autopilotUUID = (value: string) =>
    /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/.test(value);
const uuid: Check<string> = (value): value is string => typeof value === "string" && autopilotUUID(value);
const boundedText =
    (limit: number): Check<string> =>
    (value): value is string =>
        typeof value === "string" && value.length <= limit;
const bounded = <T>(check: Check<T>, limit: number): Check<T[]> =>
    Object.assign(
        (value: unknown): value is T[] => Array.isArray(value) && value.length <= limit && value.every(check),
        {
            normalize: (value: unknown) =>
                value === null
                    ? []
                    : Array.isArray(value)
                      ? value.map((item) => (check.normalize ? check.normalize(item) : item))
                      : value,
        },
    );
const strings = bounded(boundedText(4096), 128);
const opaque: Check<object | string | number | boolean | null> = (
    value,
): value is object | string | number | boolean | null => value !== undefined;
const limits = object({
    duration_seconds: integer,
    target_attempts: integer,
    rate: integer,
    concurrency: integer,
    model_calls: integer,
    tokens: integer,
    child_launches: integer,
    replans: integer,
});
const usage = object({
    target_attempts: integer,
    model_calls: integer,
    input_tokens: integer,
    output_tokens: integer,
    child_launches: integer,
    replans: integer,
});
const state = oneOf(
    "planning",
    "ready",
    "running",
    "waiting_user",
    "stopping",
    "completed",
    "partial",
    "failed",
    "cancelled",
    "interrupted",
);
const failure = object({ code: boundedText(64), message: boundedText(4096), retryable: boolean });
const continuation = refine(
    object({
        delegation_id: uuid,
        question_ids: bounded(uuid, 8),
        answer_ids: bounded(uuid, 8),
        affected_steps: integer,
        requires_effects_acknowledgement: boolean,
        ready: boolean,
        blocker: oneOf("", "WAITING_ANSWERS", "WORK_PENDING", "LIMIT", "STOPPED", "INPUTS_UNAVAILABLE"),
    }),
    (option) =>
        option.affected_steps <= 32 &&
        option.ready === (option.blocker === "") &&
        new Set(option.question_ids).size === option.question_ids.length &&
        new Set(option.answer_ids).size === option.answer_ids.length &&
        (!option.ready ||
            (option.affected_steps > 0 &&
                option.question_ids.length > 0 &&
                option.question_ids.length === option.answer_ids.length)),
);
const step = object({
    id: text,
    role: oneOf("recon", "fuzzer", "triage", "reporter"),
    objective: boundedText(4096),
    depends_on: strings,
    required: boolean,
    status: text,
    continued_by_step_id: optional(uuid),
    continuation: optional(continuation),
});
const turn = object({
    id: uuid,
    status: text,
    reply: boundedText(32768),
    failure: optional(failure),
    started_at: timestamp,
    finished_at: timestamp,
});
const event: Check<AutopilotEvent> = object({
    seq: integer,
    revision: integer,
    kind: boundedText(128),
    entity_id: boundedText(256),
    at: timestamp,
});
const scope = object({
    targets: bounded(object({ origin: text, allow_paths: strings, exclude_paths: strings, methods: strings }), 64),
    credentials: bounded(object({ ref: text, destinations: strings, headers: strings }), 64),
    redirects: text,
    allow_fuzzing: boolean,
    allow_reproduction: boolean,
});
const task: Check<AutopilotTask> = object({
    id: uuid,
    goal: boundedText(4096),
    goal_version: integer,
    backend_id: boundedText(128),
    planning_mode: optional(oneOf("", "saved_analysis")),
    state,
    revision: integer,
    plan_version: integer,
    input_refs: bounded(uuid, 64),
    constraints_ref: text,
    approved_constraints_ref: text,
    limits,
    usage,
    created_at: timestamp,
    updated_at: timestamp,
    started_at: timestamp,
    deadline_at: timestamp,
    report_ref: text,
});
const roleResult = object({
    schema_version: integer,
    outcome: text,
    summary: boundedText(32768),
    data: opaque,
    limitations: strings,
    questions: strings,
});
const positiveRevision = refine(integer, (value) => value >= 1);
const execution = refine(
    object({
        instance_id: uuid,
        revision: positiveRevision,
        state: oneOf("running", "paused"),
        phase: oneOf("orchestration", "planner", "owned_work", "report"),
        failure: optional(
            object({
                code: oneOf(
                    "ORCHESTRATION_INACTIVE",
                    "STORAGE_UNAVAILABLE",
                    "OUTCOME_UNKNOWN",
                    "OWNERSHIP_LOST",
                    "CAPACITY_LIMIT",
                    "INVALID_STATE",
                ),
                message: boundedText(4096),
            }),
        ),
        recovery: optional(object({ start_ref: uuid })),
    }),
    (value) => !value.recovery || value.state === "paused",
);
const snapshot: Check<AutopilotSnapshot> = object({
    task,
    execution: optional(execution),
    budget_revision: integer,
    watermark: integer,
    stop_requested: boolean,
    plans: bounded(object({ version: integer, constraints_ref: text, steps: bounded(step, 32) }), 4),
    steps: bounded(step, 128),
    delegations: bounded(
        object({
            id: uuid,
            step_id: text,
            plan_version: integer,
            status: text,
            result: optional(roleResult),
            failure: optional(failure),
            cleanup_pending: boolean,
        }),
        64,
    ),
    resources: bounded(
        object({ id: text, action_id: text, kind: text, resource_id: text, run_id: optional(text), status: text }),
        64,
    ),
    messages: bounded(
        object({
            id: uuid,
            kind: text,
            text: boundedText(4096),
            question_id: optional(text),
            applied: boolean,
            origin_delegation_id: optional(uuid),
        }),
        128,
    ),
    turns: bounded(turn, 32),
    events: bounded(event, 128),
    attempt_refs: bounded(uuid, 128),
    scope: optional(scope),
});
const command: Check<AutopilotCommandResult> = object({
    accepted: boolean,
    journaled: boolean,
    receipt: optional(object({ task_id: uuid, kind: text, entity_id: text, revision: integer, seq: integer })),
    turn: optional(turn),
});

// Unknown properties never become presentation fields. Identity and monotonic
// watermarks are checked again at the cache boundary after asynchronous reads.
export function readAutopilotSnapshot(value: unknown, taskID?: string): AutopilotSnapshot {
    const result = decoder("Autopilot snapshot", snapshot)(value);
    if (
        (taskID !== undefined && result.task.id !== taskID) ||
        !validEvents(result.events, result.watermark, result.task.revision)
    )
        throw new Error("The server returned a different Autopilot snapshot.");
    return result;
}
export function readAutopilotObservation(value: unknown, taskID: string, eventID?: string): AutopilotObservation {
    const result = decoder(
        "Autopilot observation",
        object({ snapshot, watermark: integer, events: bounded(event, 128), reset: boolean }),
    )(value);
    readAutopilotSnapshot(result.snapshot, taskID);
    if (
        result.watermark !== result.snapshot.watermark ||
        (eventID !== undefined && eventID !== String(result.watermark)) ||
        !validEvents(result.events, result.watermark, result.snapshot.task.revision)
    )
        throw new Error("The server returned an invalid Autopilot watermark.");
    return result;
}
export function readAutopilotCommand(value: unknown, taskID?: string): AutopilotCommandResult {
    const result = decoder("Autopilot command receipt", command)(value);
    if (
        !result.accepted ||
        (result.receipt && taskID !== undefined && result.receipt.task_id !== taskID) ||
        (result.journaled && !result.receipt) ||
        (taskID === undefined && !result.receipt)
    )
        throw new Error("The server returned an invalid Autopilot acceptance.");
    return result;
}
const tasksURL = `${API_BASE}/autopilot/tasks`;
const taskURL = (id: string) => {
    if (!autopilotUUID(id)) throw new Error("Choose a valid Autopilot task ID.");
    return `${tasksURL}/${encodeURIComponent(id)}`;
};
export async function listAutopilotTasks(offset = 0, signal?: AbortSignal): Promise<AutopilotTask[]> {
    const result = await get(tasksURL, { limit: 50, offset }, signal);
    return result === undefined ? [] : decoder("Autopilot task list", bounded(task, 50))(result);
}
export async function getAutopilotSnapshot(id: string, signal?: AbortSignal) {
    return readAutopilotSnapshot(await get(taskURL(id), undefined, signal), id);
}
const resumeRequest = object({
    start_ref: uuid,
    instance_id: uuid,
    execution_revision: positiveRevision,
    expected_revision: integer,
});
// Resume names a server-owned checkpoint; it never creates a new Start identity.
export async function resumeAutopilotTask(
    id: string,
    body: AutopilotResumeRequest,
    signal?: AbortSignal,
): Promise<AutopilotCommandResult> {
    if (!resumeRequest(body)) throw new Error("Invalid Autopilot recovery request.");
    return operationRead(async (signal) => {
        const response = await apiFetch(`${taskURL(id)}/resume`, {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify(body),
            signal,
        });
        if (!response.ok) throw new ApiClientError(response.status, await parseApiErrorResponse(response));
        if (response.status !== 202) throw new Error("The server returned an invalid recovery acknowledgement.");
        const result = readAutopilotCommand(await response.json(), id);
        if (!result.journaled || result.receipt?.kind !== "task_started")
            throw new Error("The server returned an invalid recovery receipt.");
        return result;
    }, signal);
}
export async function submitAutopilotCommand(
    action: AutopilotCommand,
    id: string,
    key: string,
    body: unknown,
    signal?: AbortSignal,
    stepID?: string,
): Promise<AutopilotCommandResult> {
    if (
        !autopilotUUID(key) ||
        ((action === "plan" || action === "stop") && body !== undefined) ||
        (action !== "continue" && stepID !== undefined)
    )
        throw new Error("Invalid Autopilot command identity or body.");
    let url = action === "create" ? tasksURL : `${taskURL(id)}/${action}`;
    if (action === "continue") {
        if (!stepID || !autopilotUUID(stepID) || body === undefined)
            throw new Error("Invalid Autopilot continuation identity or body.");
        url = `${taskURL(id)}/steps/${encodeURIComponent(stepID)}/continue`;
    }
    return operationRead(async (signal) => {
        const response = await apiFetch(url, {
            method: "POST",
            headers: { "Idempotency-Key": key, ...(body === undefined ? {} : { "Content-Type": "application/json" }) },
            ...(body === undefined ? {} : { body: JSON.stringify(body) }),
            signal,
        });
        if (!response.ok) throw new ApiClientError(response.status, await parseApiErrorResponse(response));
        if (response.status !== (action === "create" ? 201 : 202))
            throw new Error("The server returned an invalid Autopilot acceptance status.");
        return readAutopilotCommand(await response.json(), action === "create" ? undefined : id);
    }, signal);
}
const report = object({
    schema_version: integer,
    kind: text,
    task_id: uuid,
    source_ref: uuid,
    source_sha256: text,
    facts_sha256: text,
    reporter_delegation_ref: optional(text),
    reporter_required: optional(boolean),
    reporting_status: text,
    pending_steps: bounded(
        object({ ref: text, role: text, status: text, required: boolean, superseded: boolean }),
        128,
    ),
    fallback: boolean,
    summary: boundedText(32768),
    priority_finding_ids: bounded(uuid, 10000),
    recommendations: opaque,
    limitations: strings,
    questions: strings,
    question_refs: strings,
    question_count: integer,
    accounting: usage,
    accounting_revision: integer,
    created_at: timestamp,
    completion_eligible: boolean,
    manifest_complete: boolean,
});
export async function getAutopilotReport(id: string, ref: string, signal?: AbortSignal): Promise<AutopilotReport> {
    if (!autopilotUUID(ref)) throw new Error("Choose a valid report version.");
    const result = decoder(
        "Autopilot report",
        report,
    )(await get(`${taskURL(id)}/reports/${encodeURIComponent(ref)}`, undefined, signal));
    if (result.task_id !== id) throw new Error("The server returned a different task report.");
    return { ...result, reporter_required: result.reporter_required ?? false };
}
export async function getAutopilotManifest(
    id: string,
    ref: string,
    offset: number,
    signal?: AbortSignal,
): Promise<AutopilotManifest> {
    if (!autopilotUUID(ref)) throw new Error("Choose a valid report version.");
    const result = decoder(
        "Autopilot findings page",
        object({
            findings: bounded(
                object({
                    finding_ref: uuid,
                    run_refs: bounded(uuid, 64),
                    type: text,
                    status: text,
                    severity: text,
                    evidence_ref: text,
                    evidence_state: text,
                    evidence: opaque,
                }),
                50,
            ),
            total: integer,
            limit: integer,
            offset: integer,
        }),
    )(await get(`${taskURL(id)}/reports/${encodeURIComponent(ref)}/manifest`, { limit: 50, offset }, signal));
    // An offset beyond the immutable manifest is a valid empty page.
    if (
        result.offset !== offset ||
        result.limit !== 50 ||
        result.findings.length > Math.max(0, result.total - result.offset)
    )
        throw new Error("The server returned an invalid findings page.");
    return result;
}
export async function getAutopilotAttempt(id: string, ref: string, signal?: AbortSignal): Promise<AutopilotAttempt> {
    if (!autopilotUUID(ref)) throw new Error("Choose a valid attempt ID.");
    const value = await get(`${taskURL(id)}/attempts/${encodeURIComponent(ref)}`, undefined, signal);
    const result = decoder(
        "Autopilot attempt",
        object({
            ref: uuid,
            step_ref: text,
            delegation_ref: uuid,
            finding_ref: uuid,
            run_ref: uuid,
            evidence_ref: text,
            source_snapshot: object({ ref: uuid, kind: text, sha256: text, available: boolean }),
            state: oneOf("reserved", "running", "unknown", "completed", "failed", "cancelled", "interrupted"),
            result: object({
                verdict: text,
                completion_reason: text,
                runs: integer,
                completed_runs: integer,
                matched_runs: integer,
                healthy_controls: integer,
                detector_reason: optional(text),
            }),
        }),
    )(value);
    if (result.ref !== ref) throw new Error("The server returned a different attempt.");
    return result;
}
export async function exportAutopilotReport(id: string, ref: string): Promise<void> {
    if (!autopilotUUID(ref)) throw new Error("Choose a valid report version.");
    const startedAt = getAPIAccessRevision();
    const response = await apiFetch(`${taskURL(id)}/reports/${encodeURIComponent(ref)}/export`);
    if (!response.ok) throw new ApiClientError(response.status, await parseApiErrorResponse(response));
    const blob = await response.blob();
    if (blob.size > 8 * 1024 * 1024) throw new Error("The report export exceeds the supported size.");
    assertCurrentAPIAccess(startedAt);
    downloadBlob(blob, `autopilot-${id}-${ref}.json`);
}
export function autopilotError(error: unknown): Error {
    const messages: Record<string, string> = {
        UNAUTHORIZED: "API access is required.",
        NOT_FOUND: "This saved item is unavailable.",
        CONFLICT: "The task changed. Refresh it before submitting a new command.",
        INVALID_STATE: "This command is unavailable in the current task state.",
        INVALID_REQUEST: "Review the selected inputs, scope and limits.",
        PERMISSION_DENIED: "The task permissions do not allow this action.",
        BUDGET_EXHAUSTED: "The task budget has been exhausted.",
        LLM_DISABLED: "Enable the selected model profile in Configuration.",
        UNAVAILABLE: "The server is temporarily unavailable.",
        RESOURCE_LIMIT: "The server cannot accept more work right now.",
    };
    if (error instanceof ApiClientError)
        return new Error(
            messages[error.code] ?? "The server rejected this command. Refresh the task and review its settings.",
        );
    return new Error("The response could not be confirmed. Saved work may still be running.");
}
function validEvents(events: AutopilotEvent[], watermark: number, revision: number) {
    return events.every(
        (row, index) =>
            row.seq > 0 &&
            row.seq <= watermark &&
            row.revision <= revision &&
            (index === 0 || (row.seq === events[index - 1]!.seq + 1 && row.revision >= events[index - 1]!.revision)),
    );
}
