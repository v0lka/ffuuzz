import { Link, useLocation, useParams, useSearchParams } from "react-router-dom";
import { autopilotError, autopilotUUID } from "@/api/autopilot";
import {
    canBeginNewPlanningAttempt,
    canFinishAutopilotStop,
    useAutopilotCommand,
    useAutopilotSnapshot,
} from "@/hooks/autopilot";
import { useAutopilotStream } from "@/hooks/useAutopilotStream";
import { autopilotPlanningModeLabel, autopilotTerminal, type AutopilotSnapshot } from "@/types/autopilot";
import { AutopilotCommandStatus, AutopilotRecovery, AutopilotStopFinalization } from "@/components/AutopilotControls";
import { AutopilotScopeForm } from "@/components/AutopilotForm";
import {
    AutopilotAttemptView,
    AutopilotBudgets,
    AutopilotChat,
    AutopilotJournal,
    AutopilotPlanView,
    AutopilotReportView,
    AutopilotRoleCards,
} from "@/components/AutopilotWorkspace";
import { AutopilotAccess } from "@/components/AutopilotAccess";
import { WorkProgress } from "@/components/WorkProgress";
import { useSectionScroll } from "@/hooks/useSectionScroll";

const taskSectionLabels = {
    team: "Team",
    workspace: "Plan & conversation",
    budgets: "Budgets",
    scope: "Inputs & scope",
    journal: "Journal",
    results: "Saved results",
} as const;
type TaskSection = keyof typeof taskSectionLabels;

function taskSectionOrder(
    snapshot: AutopilotSnapshot | undefined,
    started: boolean,
    hasResults: boolean,
): TaskSection[] {
    if (autopilotTerminal(snapshot?.task.state) && hasResults)
        return ["results", "workspace", "team", "budgets", "scope", "journal"];
    if (!snapshot?.task.constraints_ref) return ["scope", "workspace", "budgets", "team", "journal", "results"];
    if (!started || snapshot.task.state === "waiting_user")
        return ["workspace", "scope", "budgets", "team", "journal", "results"];
    return ["team", "workspace", "budgets", "scope", "journal", "results"];
}

export default function AutopilotTaskPage() {
    return (
        <AutopilotAccess>
            <AutopilotTask />
        </AutopilotAccess>
    );
}

function AutopilotTask() {
    const params = useParams(),
        id = params.id && autopilotUUID(params.id) ? params.id : "";
    const [search] = useSearchParams(),
        task = useAutopilotSnapshot(id),
        snapshot = task.data;
    const { pathname, search: locationSearch } = useLocation();
    useSectionScroll({ prefix: "task-", ready: !!snapshot });
    const stream = useAutopilotStream(id, !!snapshot);
    const configure = useAutopilotCommand("configure", id);
    const plan = useAutopilotCommand("plan", id);
    const start = useAutopilotCommand(
        "start",
        id,
        `${snapshot?.task.plan_version ?? 0}:${snapshot?.task.constraints_ref ?? ""}`,
    );
    const stop = useAutopilotCommand("stop", id);
    if (!id) return <p role="alert">Choose a valid Autopilot task ID.</p>;
    const terminal = autopilotTerminal(snapshot?.task.state),
        stopped = snapshot?.stop_requested || terminal;
    const started = !!snapshot?.task.started_at && !snapshot.task.started_at.startsWith("0001-");
    const startAcceptedOrUnknown = start.pending || start.unknown || start.attempt?.phase === "accepted";
    const report = search.get("report") || snapshot?.task.report_ref,
        attempt = search.get("attempt");
    const busyTurn = snapshot?.turns.some((turn) => ["accepted", "reserved", "running"].includes(turn.status));
    const awaitingPlan = snapshot?.task.state === "planning" && !busyTurn;
    const acceptedPlan = plan.attempt?.phase === "accepted";
    const nextPlanAllowed = acceptedPlan && canBeginNewPlanningAttempt(snapshot, plan.attempt?.result);
    const executionPaused = snapshot?.execution?.state === "paused" && snapshot.task.state === "running" && !stopped;
    // Durable Stop takes precedence over the task's last ordinary workflow phase.
    const stopping = !terminal && (snapshot?.stop_requested || snapshot?.task.state === "stopping");
    const finalizationPending = canFinishAutopilotStop(snapshot);
    const savedState = !!task.error || ["waiting", "offline", "auth-required"].includes(stream.phase);
    const waitingForUser = !stopping && (snapshot?.task.state === "waiting_user" || snapshot?.task.state === "ready");
    const sectionOrder = taskSectionOrder(snapshot, started, !!(attempt || report));
    return (
        <div className="w-full min-w-0 space-y-6">
            <header className="ff-page-header">
                <div className="min-w-0 flex-1 basis-80">
                    <p className="ff-page-eyebrow">AUTOPILOT / HTTP TASK WORKSPACE</p>
                    <h1 className="text-2xl font-bold break-words">{snapshot?.task.goal || "Autopilot task"}</h1>
                    <p className="font-mono text-xs break-all opacity-60 mt-2">{id}</p>
                </div>
                <Link to="/autopilot" className="btn btn-sm">
                    All Autopilot tasks
                </Link>
            </header>
            {task.isPending && <p role="status">Loading task…</p>}
            {task.error && <p role="alert">{autopilotError(task.error).message}</p>}
            {snapshot && (
                <>
                    <section aria-label="Task controls" className="ff-task-controls rounded-box p-4 space-y-3">
                        <div className="flex flex-wrap gap-3 items-center">
                            <p role="status">
                                Task: <strong>{snapshot.task.state}</strong>
                                {snapshot.stop_requested ? " · Stop requested" : ""}
                            </p>
                            <span className="badge badge-outline">Updates: {stream.phase}</span>
                            <span className="text-xs opacity-60">
                                Revision {snapshot.task.revision} · event {snapshot.watermark}
                            </span>
                        </div>
                        <p className="text-xs">
                            Planning mode: {autopilotPlanningModeLabel(snapshot.task.planning_mode)}
                        </p>
                        <WorkProgress
                            observe={false}
                            label={
                                savedState
                                    ? "Showing saved task state"
                                    : terminal
                                      ? "Task ended"
                                      : finalizationPending
                                        ? "Stop finalization pending"
                                        : stopping
                                          ? "Stopping task"
                                          : snapshot.task.state === "waiting_user"
                                            ? "Waiting for your response"
                                            : executionPaused
                                              ? "Execution paused"
                                              : snapshot.task.state === "ready"
                                                ? "Plan ready for approval"
                                                : awaitingPlan
                                                  ? "Waiting for planning request"
                                                  : busyTurn
                                                    ? "Planner is working"
                                                    : "Task in progress"
                            }
                            phase={
                                savedState || snapshot.task.state === "interrupted"
                                    ? "unknown"
                                    : terminal
                                      ? snapshot.task.state === "completed"
                                          ? "finished"
                                          : "error"
                                      : finalizationPending ||
                                          executionPaused ||
                                          waitingForUser ||
                                          (!stopping && awaitingPlan)
                                        ? "waiting"
                                        : "active"
                            }
                            since={snapshot.task.started_at}
                            asOf={
                                savedState || terminal || finalizationPending || executionPaused || waitingForUser
                                    ? snapshot.task.updated_at
                                    : undefined
                            }
                            timingLabel="Since task start"
                            updatedAt={snapshot.task.updated_at}
                        />
                        {!savedState && !stopping && snapshot.task.state === "waiting_user" && (
                            <Link
                                to={{ pathname, search: locationSearch, hash: "#task-workspace" }}
                                preventScrollReset
                                className="btn btn-primary btn-sm"
                            >
                                Open conversation
                            </Link>
                        )}
                        {["waiting", "offline", "auth-required"].includes(stream.phase) && (
                            <p className="text-sm">
                                Live observation is interrupted. The last saved task state remains visible. Reconnecting
                                only reads existing work.
                            </p>
                        )}
                        {!stopped && !started && snapshot.task.state === "ready" && (
                            <section
                                aria-label="Plan approval summary"
                                className="rounded-box border border-base-300 bg-base-200 p-3 text-sm space-y-2"
                            >
                                <h2 className="font-semibold">Review before Start</h2>
                                <p>
                                    Saved plan <strong>{snapshot.task.plan_version}</strong> ·{" "}
                                    {snapshot.task.input_refs.length} input snapshots
                                </p>
                                {snapshot.scope ? (
                                    <>
                                        {snapshot.scope.targets.map((target) => (
                                            <p key={target.origin} className="break-words">
                                                <strong>{target.origin}</strong> · {target.methods.join(", ")} · allowed
                                                paths: {target.allow_paths.join(", ")} · excluded paths:{" "}
                                                {target.exclude_paths.join(", ") || "none"}
                                            </p>
                                        ))}
                                        <p>
                                            Fuzzing: {snapshot.scope.allow_fuzzing ? "allowed" : "not allowed"} ·
                                            reproduction:{" "}
                                            {snapshot.scope.allow_reproduction ? "allowed" : "not allowed"} · redirects:{" "}
                                            {snapshot.scope.redirects}
                                        </p>
                                    </>
                                ) : (
                                    <p className="text-warning">
                                        Saved scope details are unavailable in this snapshot.
                                    </p>
                                )}
                                <p>
                                    Limits: {snapshot.task.limits.duration_seconds}s ·{" "}
                                    {snapshot.task.limits.target_attempts.toLocaleString()} HTTP attempts ·{" "}
                                    {snapshot.task.limits.rate} requests/s · {snapshot.task.limits.concurrency}{" "}
                                    concurrent requests
                                </p>
                                <p>
                                    Model calls: {snapshot.task.limits.model_calls.toLocaleString()} · tokens:{" "}
                                    {snapshot.task.limits.tokens.toLocaleString()} · role launches:{" "}
                                    {snapshot.task.limits.child_launches} · replans: {snapshot.task.limits.replans}
                                </p>
                                <p className="text-xs opacity-75 break-all">
                                    Scope version: {snapshot.task.constraints_ref}
                                </p>
                                <Link
                                    className="link text-sm"
                                    to={{ pathname, search: locationSearch, hash: "#task-scope" }}
                                    preventScrollReset
                                >
                                    Review full inputs, scope and permissions
                                </Link>
                                <p className="text-xs opacity-75">
                                    Start approves the saved plan and scope shown here. Unsaved scope edits below are
                                    not included.
                                </p>
                            </section>
                        )}
                        <div className="flex flex-wrap gap-2">
                            <button
                                className="btn btn-sm"
                                disabled={
                                    stopped ||
                                    started ||
                                    startAcceptedOrUnknown ||
                                    snapshot.task.state === "waiting_user" ||
                                    !snapshot.task.constraints_ref ||
                                    !snapshot.task.input_refs.length ||
                                    busyTurn ||
                                    plan.pending ||
                                    plan.unknown ||
                                    (acceptedPlan && !nextPlanAllowed)
                                }
                                onClick={() => {
                                    void (acceptedPlan ? plan.newPlanningAttempt() : plan.submit()).catch(() => {});
                                }}
                            >
                                {snapshot.task.plan_version ? "Ask Planner to update plan" : "Prepare plan"}
                            </button>
                            <button
                                className="btn btn-primary btn-sm"
                                disabled={
                                    stopped ||
                                    snapshot.task.state !== "ready" ||
                                    !snapshot.task.plan_version ||
                                    busyTurn ||
                                    start.pending ||
                                    start.unknown ||
                                    start.attempt?.phase === "accepted"
                                }
                                onClick={() => {
                                    void start
                                        .submit({
                                            expected_revision: snapshot.task.revision,
                                            plan_version: snapshot.task.plan_version,
                                            constraints_ref: snapshot.task.constraints_ref,
                                        })
                                        .catch(() => {});
                                }}
                            >
                                Start approved plan {snapshot.task.plan_version || ""}
                            </button>
                            <button
                                className="btn btn-error btn-sm"
                                disabled={
                                    terminal ||
                                    stop.pending ||
                                    stop.attempt?.phase === "accepted" ||
                                    snapshot.stop_requested
                                }
                                onClick={() => {
                                    void stop.submit().catch(() => {});
                                }}
                            >
                                Stop task
                            </button>
                            <button
                                className="btn btn-ghost btn-sm"
                                disabled={task.isFetching}
                                onClick={() => {
                                    void task.refetch();
                                    stream.retry();
                                }}
                            >
                                Refresh saved state
                            </button>
                        </div>
                        <p className="text-xs opacity-70">
                            Start approves exactly plan {snapshot.task.plan_version} and scope{" "}
                            {snapshot.task.constraints_ref || "not configured"}. Stop is available while a Start receipt
                            is still unknown.
                        </p>
                        {finalizationPending && (
                            <AutopilotStopFinalization command={stop} failure={snapshot.execution?.failure?.code} />
                        )}
                        <AutopilotRecovery
                            snapshot={snapshot}
                            blocked={
                                start.pending ||
                                start.unknown ||
                                stop.pending ||
                                stop.unknown ||
                                stop.attempt?.phase === "accepted"
                            }
                        />
                        <AutopilotCommandStatus command={plan} label="Plan" />
                        <AutopilotCommandStatus command={start} label="Start" />
                        <AutopilotCommandStatus command={stop} label="Stop" />
                    </section>
                    <nav aria-label="Task sections" className="ff-section-nav">
                        {sectionOrder
                            .filter((section) => section !== "results" || attempt || report)
                            .map((section) => (
                                <Link
                                    key={section}
                                    to={{ pathname, search: locationSearch, hash: `#task-${section}` }}
                                    preventScrollReset
                                >
                                    {taskSectionLabels[section]}
                                </Link>
                            ))}
                    </nav>
                    {/* Keys keep each form and observer mounted when the task stage changes its reading order. */}
                    {[
                        <div key="team" id="task-team" className="ff-anchor-section">
                            <AutopilotRoleCards snapshot={snapshot} live={!task.error && stream.phase === "live"} />
                        </div>,
                        <div
                            key="workspace"
                            id="task-workspace"
                            className="ff-anchor-section grid xl:grid-cols-2 gap-5 items-start"
                        >
                            <AutopilotPlanView snapshot={snapshot} />
                            <AutopilotChat snapshot={snapshot} />
                        </div>,
                        <div key="budgets" id="task-budgets" className="ff-anchor-section">
                            <AutopilotBudgets snapshot={snapshot} />
                        </div>,
                        <details
                            key="scope"
                            id="task-scope"
                            className="ff-anchor-section rounded-box border border-base-300 p-4 space-y-4"
                            open={!snapshot.task.constraints_ref}
                        >
                            <summary className="font-semibold cursor-pointer">Inputs, scope and permissions</summary>
                            {snapshot.scope && (
                                <div className="text-xs space-y-1 my-3" aria-label="Saved task scope">
                                    {snapshot.scope.targets.map((target) => (
                                        <p key={target.origin} className="break-all">
                                            {target.origin} · {target.methods.join(", ")} · allowed{" "}
                                            {target.allow_paths.join(", ")} · excluded{" "}
                                            {target.exclude_paths.join(", ") || "none"}
                                        </p>
                                    ))}
                                    <p>
                                        Fuzzer: {snapshot.scope.allow_fuzzing ? "allowed" : "not allowed"} ·
                                        Reproduction: {snapshot.scope.allow_reproduction ? "allowed" : "not allowed"} ·
                                        Redirects: {snapshot.scope.redirects}
                                    </p>
                                </div>
                            )}
                            {started && (
                                <p className="text-xs my-3">
                                    Inputs and scope are fixed after Start. Use the conversation to answer questions or
                                    guide the current task.
                                </p>
                            )}
                            <AutopilotScopeForm
                                key={id}
                                snapshot={snapshot}
                                locked={
                                    !!stopped ||
                                    started ||
                                    !!startAcceptedOrUnknown ||
                                    snapshot.task.state === "running" ||
                                    configure.pending ||
                                    configure.unknown ||
                                    !!busyTurn
                                }
                                onSubmit={(body) => {
                                    void configure.submit(body).catch(() => {});
                                }}
                            />
                            <AutopilotCommandStatus command={configure} label="Configure" />
                        </details>,
                        <div key="journal" id="task-journal" className="ff-anchor-section">
                            <AutopilotJournal snapshot={snapshot} />
                        </div>,
                        ...(attempt || report
                            ? [
                                  <div key="results" id="task-results" className="ff-anchor-section space-y-4">
                                      {attempt && <AutopilotAttemptView key={attempt} id={id} reference={attempt} />}
                                      {report && (
                                          <>
                                              <Link
                                                  className="link text-xs break-all"
                                                  to={`?report=${encodeURIComponent(report)}`}
                                              >
                                                  Link to report version {report}
                                              </Link>
                                              <AutopilotReportView key={report} id={id} reference={report} />
                                          </>
                                      )}
                                  </div>,
                              ]
                            : []),
                    ].sort(
                        (left, right) =>
                            sectionOrder.indexOf(left.key as TaskSection) -
                            sectionOrder.indexOf(right.key as TaskSection),
                    )}
                </>
            )}
        </div>
    );
}
