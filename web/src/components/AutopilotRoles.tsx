import { useState } from "react";
import {
    Activity,
    Circle,
    CircleAlert,
    CircleCheck,
    CircleDashed,
    CircleHelp,
    Clock3,
    Hand,
    Hourglass,
    Octagon,
} from "lucide-react";
import type { AutopilotSnapshot } from "@/types/autopilot";
import {
    autopilotRoleIDs,
    autopilotRoleProfiles,
    autopilotRolePresentation,
    automaticAutopilotRole,
    roleStateLabels,
    type AutopilotRoleID,
    type RoleState,
} from "@/utils/autopilotRoles";
import { AutopilotFrog } from "./AutopilotFrog";
import { WorkProgress } from "./WorkProgress";
import { useObservedActivity } from "@/hooks/observedActivity";

const stateIcons = {
    idle: Circle,
    waiting: Clock3,
    working: Activity,
    completed: CircleCheck,
    needs_input: Hand,
    partial: CircleAlert,
    failed: CircleAlert,
    settling: Hourglass,
    stopping: Hourglass,
    stopped: Octagon,
    unknown: CircleHelp,
};
function savedActivity(state: RoleState, live: boolean) {
    return !live && ["idle", "working", "settling", "stopping"].includes(state);
}

function RoleMarker({ state, live, compact = false }: { state: RoleState; live: boolean; compact?: boolean }) {
    if (compact && !savedActivity(state, live) && ["idle", "waiting", "working"].includes(state)) {
        return <span className="ff-role-dot" data-working={state === "working"} aria-hidden="true" />;
    }
    const Icon = savedActivity(state, live) ? CircleHelp : (stateIcons[state] ?? CircleDashed);
    const color =
        savedActivity(state, live) || ["needs_input", "partial", "unknown", "stopping", "settling"].includes(state)
            ? "text-warning"
            : state === "failed"
              ? "text-error"
              : state === "completed"
                ? "text-success"
                : "text-base-content/80";
    return <Icon className={`h-4 w-4 shrink-0 ${color}`} aria-hidden="true" />;
}

function RoleStatus({ state, live, icon = true }: { state: RoleState; live: boolean; icon?: boolean }) {
    const color =
        state === "completed"
            ? "text-success"
            : state === "failed"
              ? "text-error"
              : savedActivity(state, live) ||
                  ["needs_input", "partial", "unknown", "stopping", "settling"].includes(state)
                ? "text-warning"
                : "text-base-content/80";
    return (
        <span role="status" className={`inline-flex items-center gap-1.5 text-sm ${color}`}>
            {icon && <RoleMarker state={state} live={live} />}
            {savedActivity(state, live) ? `Saved: ${roleStateLabels[state]}` : roleStateLabels[state]}
        </span>
    );
}

export function AutopilotRoleCards({ snapshot, live = true }: { snapshot: AutopilotSnapshot; live?: boolean }) {
    const [inspection, setInspection] = useState<{ task: string; role: AutopilotRoleID } | null>(null);
    const rows = autopilotRoleIDs.map((role) => autopilotRolePresentation(snapshot, role));
    const automatic = automaticAutopilotRole(rows);
    const manual = inspection?.task === snapshot.task.id;
    const selected = manual ? inspection.role : automatic;
    const focused = rows.find((row) => row.role === selected)!;
    const profile = autopilotRoleProfiles[selected];
    const selectedSteps = new Set(snapshot.steps.filter((step) => step.role === selected).map((step) => step.id));
    const savedDelegations = snapshot.delegations.filter((delegation) => selectedSteps.has(delegation.step_id));
    const plannerTurn = selected === "planner" ? snapshot.turns[snapshot.turns.length - 1] : undefined;
    const current = rows.find((row) => row.role === automatic)!;
    const terminal = ["completed", "cancelled"].includes(snapshot.task.state);
    const actions = {
        planner: "Planning",
        recon: "Inspecting inputs",
        fuzzer: "Running checks",
        triage: "Reviewing findings",
        reporter: "Preparing report",
    };
    useObservedActivity(
        terminal
            ? null
            : {
                  kind: "autopilot",
                  label: !live
                      ? "Autopilot · Saved state"
                      : current.state === "working"
                        ? `Autopilot · ${actions[current.role]}`
                        : snapshot.task.state === "ready" && snapshot.task.plan_version > 0 && current.state === "idle"
                          ? "Autopilot · Plan ready"
                          : current.state === "idle"
                            ? "Autopilot · No activity observed"
                            : `Autopilot · ${roleStateLabels[current.state]}`,
                  phase:
                      !live || current.state === "unknown"
                          ? "unknown"
                          : current.state === "working"
                            ? "active"
                            : current.state === "failed" || current.state === "partial"
                              ? "error"
                              : current.state === "stopping" || current.state === "settling"
                                ? "transition"
                                : "waiting",
                  detail: snapshot.task.goal,
                  updatedAt: snapshot.task.updated_at,
                  attention: current.state === "needs_input",
                  href: current.state === "needs_input" ? "#task-workspace" : "#task-team",
              },
    );
    return (
        <section
            aria-label="Autopilot roles"
            className="rounded-box border border-base-300 bg-base-100 p-4 sm:p-5 space-y-4"
        >
            <header className="flex flex-wrap items-center justify-between gap-3">
                <h2 className="font-semibold text-lg">Task team</h2>
                <div className="flex flex-wrap items-center gap-2">
                    <span className="text-xs opacity-70">{manual ? "Manual view" : "Automatic focus"}</span>
                    {manual && (
                        <button type="button" className="btn btn-ghost btn-sm" onClick={() => setInspection(null)}>
                            Follow activity
                        </button>
                    )}
                </div>
            </header>
            {!live && (
                <p className="text-xs text-warning">Showing saved role states. Current activity is not confirmed.</p>
            )}
            <div className="grid gap-4 lg:grid-cols-[minmax(0,1fr)_minmax(18rem,1fr)]">
                <section aria-label="Role focus" className="rounded-box bg-base-200 p-4 min-w-0 space-y-4">
                    <div className="flex flex-wrap items-center gap-4">
                        <AutopilotFrog
                            role={selected}
                            state={focused.state}
                            animate={false}
                            className="h-28 w-28 sm:h-36 sm:w-36 shrink-0"
                        />
                        <div className="min-w-0 space-y-2">
                            <h3 className="text-xl font-semibold" aria-live="polite">
                                {profile.name}
                            </h3>
                            <RoleStatus state={focused.state} live={live} />
                        </div>
                    </div>
                    <p className="text-sm">{profile.purpose}</p>
                    <div>
                        <p className="text-xs opacity-70">Task totals</p>
                        <dl className="ff-process-metrics">
                            <div>
                                <dt>HTTP attempts</dt>
                                <dd>{snapshot.task.usage.target_attempts.toLocaleString()}</dd>
                            </div>
                            <div>
                                <dt>Model calls</dt>
                                <dd>{snapshot.task.usage.model_calls.toLocaleString()}</dd>
                            </div>
                            <div>
                                <dt>Tokens</dt>
                                <dd>
                                    {(
                                        snapshot.task.usage.input_tokens + snapshot.task.usage.output_tokens
                                    ).toLocaleString()}
                                </dd>
                            </div>
                        </dl>
                    </div>
                    {selected !== "planner" && (
                        <p className="text-xs opacity-80">
                            In the saved snapshot: assignments {savedDelegations.length} · results{" "}
                            {savedDelegations.filter((delegation) => delegation.result).length}
                        </p>
                    )}
                    {plannerTurn && (
                        <WorkProgress
                            observe={false}
                            label={live ? "Planner turn" : "Saved Planner turn"}
                            phase={
                                !live
                                    ? "unknown"
                                    : focused.state === "working"
                                      ? "active"
                                      : focused.state === "completed"
                                        ? "finished"
                                        : focused.state === "failed"
                                          ? "error"
                                          : "waiting"
                            }
                            since={plannerTurn.started_at}
                            until={plannerTurn.finished_at}
                            asOf={!live || focused.state !== "working" ? snapshot.task.updated_at : undefined}
                        />
                    )}
                    {focused.detail && <p className="text-sm whitespace-pre-wrap break-words">{focused.detail}</p>}
                    <div
                        className="border-t border-base-300 pt-3 space-y-2"
                        aria-label={`Latest saved result for ${profile.name}`}
                    >
                        <h4 className="font-medium text-sm">Latest saved result</h4>
                        {focused.latest ? (
                            <>
                                <p className="text-xs opacity-70">
                                    {focused.latest.historical
                                        ? "Saved history from an earlier step"
                                        : "Saved role result"}
                                    {focused.latest.outcome ? ` · ${focused.latest.outcome}` : ""}
                                </p>
                                <p className="text-sm whitespace-pre-wrap break-words">{focused.latest.summary}</p>
                            </>
                        ) : (
                            <p className="text-sm opacity-70">
                                {focused.resultOrderUnknown
                                    ? "Several results are saved. Their order is unavailable in this snapshot; see the plan history."
                                    : "No saved results yet."}
                            </p>
                        )}
                    </div>
                </section>
                <div className="grid content-start">
                    {rows.map((row) => (
                        <article
                            key={row.role}
                            aria-label={`${autopilotRoleProfiles[row.role].name} role`}
                            className={`ff-role-option${selected === row.role ? " is-selected" : ""}`}
                        >
                            <button
                                type="button"
                                aria-label={`Inspect ${autopilotRoleProfiles[row.role].name}`}
                                aria-pressed={selected === row.role}
                                className="ff-role-button focus-visible:outline-2 focus-visible:outline-primary focus-visible:outline-offset-2"
                                onClick={() => setInspection({ task: snapshot.task.id, role: row.role })}
                            >
                                <span className="ff-role-marker">
                                    <RoleMarker state={row.state} live={live} compact />
                                </span>
                                <span className="flex-1 min-w-0">
                                    <span className="block font-semibold">{autopilotRoleProfiles[row.role].name}</span>
                                </span>
                                <RoleStatus state={row.state} live={live} icon={false} />
                            </button>
                        </article>
                    ))}
                </div>
            </div>
        </section>
    );
}
