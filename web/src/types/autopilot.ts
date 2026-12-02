import type * as Wire from "./control-api.generated";

// Backend-owned public DTOs; the UI only normalizes nullable list collections.
// Private claims, prepared inputs and credential values are not wire fields.
type Lists<T> = { [K in keyof T]: T[K] extends (infer Item)[] | null ? Item[] : T[K] };
export type AutopilotState = Wire.State;
export type AutopilotPlanningMode = Wire.PlanningMode;
export type AutopilotLimits = Wire.Limits;
export type AutopilotUsage = Wire.Usage;
export type AutopilotTask = Lists<Wire.AutopilotTask>;
export type AutopilotContinuation = Lists<Wire.AutopilotContinuationOption>;
export type AutopilotStep = Omit<Lists<Wire.AutopilotStep>, "continuation"> & { continuation?: AutopilotContinuation };
export type AutopilotPlan = Omit<Wire.AutopilotPlan, "steps"> & { steps: AutopilotStep[] };
export type AutopilotFailure = Wire.RoleFailure;
export type AutopilotRoleResult = Lists<Wire.RoleResult>;
export type AutopilotDelegation = Omit<Wire.AutopilotDelegation, "result"> & { result?: AutopilotRoleResult };
export type AutopilotTurn = Wire.AutopilotTurn;
export type AutopilotResource = Wire.Resource;
export type AutopilotMessage = Wire.Message;
export type AutopilotEvent = Wire.Event;
export type AutopilotScope = Omit<Wire.AutopilotScope, "targets" | "credentials"> & {
    targets: Lists<Wire.AutopilotTarget>[];
    credentials: Lists<Wire.AutopilotCredential>[];
};
export type AutopilotSnapshot = Omit<
    Wire.AutopilotSnapshot,
    | "task"
    | "plans"
    | "steps"
    | "delegations"
    | "resources"
    | "messages"
    | "turns"
    | "events"
    | "attempt_refs"
    | "scope"
> & {
    task: AutopilotTask;
    plans: AutopilotPlan[];
    steps: AutopilotStep[];
    delegations: AutopilotDelegation[];
    resources: AutopilotResource[];
    messages: AutopilotMessage[];
    turns: AutopilotTurn[];
    events: AutopilotEvent[];
    attempt_refs: string[];
    scope?: AutopilotScope;
};
export type AutopilotObservation = Omit<Wire.AutopilotObservation, "snapshot" | "events"> & {
    snapshot: AutopilotSnapshot;
    events: AutopilotEvent[];
};
export type AutopilotCommandResult = Wire.AutopilotCommandResult;
export type AutopilotExecution = NonNullable<Wire.AutopilotSnapshot["execution"]>;
export type AutopilotResumeRequest = Wire.AutopilotResumeRequest;
export type AutopilotCommand = "create" | "configure" | "plan" | "start" | "stop" | "messages" | "answers" | "continue";
export type AutopilotCreateRequest = Wire.AutopilotCreateRequest;
export type AutopilotConfigureRequest = Omit<Wire.AutopilotConfigureRequest, "recording_ids" | "scope"> & {
    recording_ids: string[];
    scope: AutopilotScope;
};
export type AutopilotStartRequest = Wire.AutopilotStartRequest;
export type AutopilotMessageRequest = Wire.AutopilotMessageRequest;
export type AutopilotAnswerRequest = Wire.AutopilotAnswerRequest;
export type AutopilotContinueRequest = Lists<Wire.AutopilotContinueRequest>;
export type AutopilotReport = Lists<Wire.TaskReport>;
export type AutopilotReportFinding = Lists<Wire.ReportFinding>;
export type AutopilotManifest = Omit<Wire.AutopilotManifestView, "findings"> & { findings: AutopilotReportFinding[] };
export type AutopilotAttempt = Wire.ReportAttempt;
export const autopilotPlanningModeLabel = (mode?: AutopilotPlanningMode) =>
    mode === "saved_analysis" ? "Saved-data analysis" : "Unrestricted plan";
export const autopilotTerminal = (state?: AutopilotState) =>
    state !== undefined && ["completed", "partial", "failed", "cancelled", "interrupted"].includes(state);
export const defaultAutopilotLimits: AutopilotLimits = {
    duration_seconds: 1800,
    target_attempts: 1000,
    rate: 5,
    concurrency: 2,
    model_calls: 40,
    tokens: 200000,
    child_launches: 12,
    replans: 3,
};
