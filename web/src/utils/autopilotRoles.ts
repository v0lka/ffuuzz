import type { AutopilotDelegation, AutopilotSnapshot } from "@/types/autopilot";

export const autopilotRoleProfiles = {
    planner: { name: "Planner", purpose: "Plans the work and coordinates the team." },
    recon: { name: "Recon", purpose: "Inspects selected recordings and available inputs." },
    fuzzer: { name: "Fuzzer", purpose: "Runs authorized HTTP checks." },
    triage: { name: "Triage", purpose: "Reviews findings and controlled reproduction results." },
    reporter: { name: "Reporter", purpose: "Builds a report from saved results." },
} as const;
export type AutopilotRoleID = keyof typeof autopilotRoleProfiles;
export const autopilotRoleIDs = Object.keys(autopilotRoleProfiles) as AutopilotRoleID[];
export const roleLabels = Object.fromEntries(
    autopilotRoleIDs.map((role) => [role, autopilotRoleProfiles[role].name]),
) as Record<AutopilotRoleID, string>;
export type RoleState =
    | "idle"
    | "waiting"
    | "working"
    | "completed"
    | "needs_input"
    | "partial"
    | "failed"
    | "settling"
    | "stopping"
    | "stopped"
    | "unknown";
export const roleStateLabels: Record<RoleState, string> = {
    idle: "Idle",
    waiting: "Waiting",
    working: "Working",
    completed: "Ready",
    needs_input: "Needs input",
    partial: "Partial",
    failed: "Failed",
    settling: "Finishing work",
    stopping: "Stopping",
    stopped: "Stopped",
    unknown: "State unknown",
};
export interface RolePresentation {
    role: AutopilotRoleID;
    state: RoleState;
    busy: boolean;
    detail?: string;
    latest?: { summary: string; outcome?: string; historical: boolean };
    resultOrderUnknown: boolean;
}
const active = (status: string) =>
    ["accepted", "reserved", "running", "starting", "active", "STARTING", "RUNNING", "STOPPING"].includes(status);
const finishedResource = (status: string) => ["completed", "failed", "cancelled"].includes(status);

// Delegations are sorted by UUID on the wire, not by completion time. Retained
// completion events establish recency; admission versions are a secondary order.
// If neither distinguishes results, do not manufacture a "latest" result.
function savedResult(snapshot: AutopilotSnapshot, children: AutopilotDelegation[]) {
    const results = children.filter((child) => child.result);
    const completions = new Map(
        snapshot.events
            .filter((event) => event.kind === "delegation_completed")
            .map((event) => [event.entity_id, event.seq]),
    );
    const observed = results.filter((child) => completions.has(child.id));
    if (observed.length) return observed.reduce((a, b) => (completions.get(a.id)! > completions.get(b.id)! ? a : b));
    const newestVersion = Math.max(...results.map((child) => child.plan_version));
    const candidates = results.filter((child) => child.plan_version === newestVersion);
    return candidates.length === 1 ? candidates[0] : undefined;
}

export function autopilotRolePresentation(snapshot: AutopilotSnapshot, role: AutopilotRoleID): RolePresentation {
    const allSteps = snapshot.steps.filter((step) => step.role === role);
    const stepIDs = new Set(allSteps.map((step) => step.id));
    const children = snapshot.delegations.filter((child) => stepIDs.has(child.step_id));
    const currentSteps = (snapshot.plans.find((plan) => plan.version === snapshot.task.plan_version)?.steps ?? [])
        .filter((step) => step.role === role)
        .map((step) => allSteps.find((saved) => saved.id === step.id) ?? step)
        .filter((step) => !step.continued_by_step_id);
    const currentIDs = new Set(currentSteps.map((step) => step.id));
    const currentChildren = children.filter((child) => currentIDs.has(child.step_id));
    const retained = savedResult(snapshot, children);
    const presentation: RolePresentation = {
        role,
        state: "waiting",
        busy: false,
        latest: retained?.result
            ? {
                  summary: retained.result.summary,
                  outcome: retained.result.outcome,
                  historical: !currentIDs.has(retained.step_id),
              }
            : undefined,
        resultOrderUnknown: !retained && children.filter((child) => child.result).length > 1,
    };
    const stop = snapshot.stop_requested || ["stopping", "cancelled"].includes(snapshot.task.state);
    const resourceKind = role === "fuzzer" ? "run" : role === "triage" ? "reproduction" : undefined;
    const resources = resourceKind
        ? snapshot.resources.filter((resource) => resource.kind === resourceKind && !finishedResource(resource.status))
        : [];
    const cleanup = children.some((child) => child.cleanup_pending);
    const running =
        children.some((child) => active(child.status)) || resources.some((resource) => active(resource.status));
    const uncertain =
        children.some((child) => child.status === "unknown") || resources.some((resource) => !active(resource.status));
    const busy = cleanup || running || uncertain;

    if (role === "planner") {
        const latestTurn = snapshot.turns[snapshot.turns.length - 1];
        const savedTurn = [...snapshot.turns].reverse().find((turn) => turn.reply);
        presentation.latest = savedTurn
            ? { summary: savedTurn.reply, historical: savedTurn.id !== latestTurn?.id }
            : undefined;
        presentation.resultOrderUnknown = false;
        presentation.busy = snapshot.turns.some((turn) => active(turn.status) || turn.status === "unknown");
        if (presentation.busy)
            presentation.state = stop
                ? "stopping"
                : snapshot.turns.some((turn) => turn.status === "unknown")
                  ? "unknown"
                  : "working";
        else if (snapshot.task.state === "cancelled") presentation.state = "stopped";
        else if (snapshot.task.state === "completed") presentation.state = "completed";
        else if (snapshot.task.state === "interrupted") presentation.state = "unknown";
        else if (latestTurn?.failure) {
            presentation.state = "failed";
            presentation.detail = `${latestTurn.failure.code}: ${latestTurn.failure.message}`;
        } else if (
            snapshot.task.state === "waiting_user" &&
            snapshot.messages.some(
                (question) =>
                    question.kind === "question" &&
                    !question.origin_delegation_id &&
                    !snapshot.messages.some((answer) => answer.kind === "answer" && answer.question_id === question.id),
            )
        )
            presentation.state = "needs_input";
        else if (stop) presentation.state = "stopping";
        else if (["partial", "failed"].includes(snapshot.task.state)) presentation.state = "partial";
        else presentation.state = "idle";
        return presentation;
    }

    if (busy) {
        presentation.busy = true;
        presentation.state = stop ? "stopping" : cleanup ? "settling" : uncertain ? "unknown" : "working";
        presentation.detail = cleanup
            ? "Completion of this role's work is not yet confirmed."
            : resources.length
              ? role === "triage"
                  ? "Observing controlled reproduction."
                  : "Observing the HTTP campaign."
              : undefined;
    } else if (
        currentSteps.length > 0 &&
        currentSteps.every(
            (step) =>
                step.status === "completed" &&
                currentChildren.some(
                    (child) =>
                        child.step_id === step.id && child.status === "completed" && child.result?.outcome === "ready",
                ),
        )
    ) {
        presentation.state = "completed";
    } else if (snapshot.task.state === "cancelled") presentation.state = "stopped";
    else if (
        currentSteps.some((step) => step.status === "failed") ||
        currentChildren.some((child) => child.status === "failed")
    ) {
        presentation.state = "failed";
        const failure = currentChildren.find((child) => child.failure)?.failure;
        if (failure) presentation.detail = `${failure.code}: ${failure.message}`;
    } else if (
        currentSteps.some((step) => step.status === "needs_input") ||
        currentChildren.some((child) => child.result?.outcome === "needs_input")
    )
        presentation.state = "needs_input";
    else if (
        currentSteps.some((step) => step.status === "partial") ||
        currentChildren.some((child) => child.result?.outcome === "partial")
    )
        presentation.state = "partial";
    else if (currentSteps.some((step) => ["interrupted", "unknown"].includes(step.status)))
        presentation.state = "unknown";
    else if (currentSteps.length > 0 && currentSteps.every((step) => step.status === "cancelled"))
        presentation.state = "stopped";
    else if (currentSteps.length > 0 && currentSteps.every((step) => step.status === "completed"))
        presentation.state = "unknown";
    else if (stop && currentSteps.length > 0) presentation.state = "stopping";
    return presentation;
}

export function automaticAutopilotRole(rows: RolePresentation[]): AutopilotRoleID {
    return (
        rows.find((row) => row.role !== "planner" && row.busy)?.role ??
        rows.find((row) => row.busy)?.role ??
        rows.find(
            (row) => row.role !== "planner" && ["failed", "needs_input", "unknown", "partial"].includes(row.state),
        )?.role ??
        rows.find((row) => row.role === "reporter" && row.state === "completed")?.role ??
        "planner"
    );
}
