import { useState } from "react";
import { Link, useNavigate } from "react-router-dom";
import { useAutopilotCommand, useAutopilotTasks } from "@/hooks/autopilot";
import { AutopilotCreateForm } from "@/components/AutopilotForm";
import { AutopilotCommandStatus } from "@/components/AutopilotControls";
import { autopilotError } from "@/api/autopilot";
import { AutopilotAccess } from "@/components/AutopilotAccess";
import { autopilotPlanningModeLabel } from "@/types/autopilot";
import { useCommandNavigation } from "@/hooks/useCommandNavigation";

export default function AutopilotPage() {
    return (
        <AutopilotAccess>
            <AutopilotTasks />
        </AutopilotAccess>
    );
}

function AutopilotTasks() {
    const [offset, setOffset] = useState(0),
        tasks = useAutopilotTasks(offset),
        create = useAutopilotCommand("create");
    const navigate = useNavigate();
    const captureNavigation = useCommandNavigation();
    const submit = (body?: unknown) => {
        const canOpen = captureNavigation();
        return (body === undefined ? create.retry() : create.submit(body)).then(({ receipt }) => {
            if (receipt && canOpen()) navigate(`/autopilot/${encodeURIComponent(receipt.task_id)}`);
        });
    };
    return (
        <div className="w-full min-w-0 space-y-6">
            <header className="ff-page-header">
                <div className="min-w-0">
                    <p className="ff-page-eyebrow">WORKSPACE / AUTOPILOT · HTTP</p>
                    <h1 className="text-2xl font-bold">Autopilot</h1>
                    <p className="ff-page-intro">
                        Choose saved HTTP recordings, set a goal and approve a plan. Planner coordinates Recon, Fuzzer,
                        Triage and Reporter within your permissions and budgets.
                    </p>
                </div>
                <Link className="btn btn-sm" to="/recordings">
                    Open HTTP traffic
                </Link>
            </header>
            <div className="grid gap-6 min-w-0 xl:grid-cols-[minmax(0,1.6fr)_minmax(20rem,1fr)] items-start">
                <section aria-label="New Autopilot task" className="ff-overview-panel space-y-4">
                    <div>
                        <p className="ff-page-eyebrow">01 / DEFINE THE TASK</p>
                        <h2 className="font-semibold text-lg">New task</h2>
                        <p className="text-sm opacity-70 mt-1">
                            Create the task first; review its inputs, scope and plan before Start.
                        </p>
                    </div>
                    {create.attempt?.phase !== "accepted" && (
                        <AutopilotCreateForm locked={create.pending || create.unknown} onSubmit={submit} />
                    )}
                    <AutopilotCommandStatus
                        command={create}
                        label="Create"
                        onRetry={() => {
                            void submit().catch(() => {});
                        }}
                    />
                    {create.attempt?.result?.receipt && (
                        <div className="flex flex-wrap items-center gap-3">
                            <Link className="link text-sm" to={`/autopilot/${create.attempt.result.receipt.task_id}`}>
                                Open created task
                            </Link>
                            <button
                                type="button"
                                className="btn btn-outline btn-sm"
                                onClick={() => {
                                    create.newCreationDraft();
                                }}
                            >
                                Create another task
                            </button>
                        </div>
                    )}
                </section>
                <section aria-label="Saved Autopilot tasks" className="ff-overview-panel space-y-4">
                    <div>
                        <p className="ff-page-eyebrow">02 / CONTINUE OBSERVING</p>
                        <h2 className="font-semibold text-lg">Saved tasks</h2>
                        <p className="text-sm opacity-70 mt-1">
                            Open a task to view its team, plan and saved progress.
                        </p>
                    </div>
                    {tasks.isPending && <p role="status">Loading tasks…</p>}
                    {tasks.error && <p role="alert">{autopilotError(tasks.error).message}</p>}
                    {tasks.data?.length === 0 && <p className="text-sm opacity-70">No saved tasks on this page.</p>}
                    <ul className="space-y-3">
                        {tasks.data?.map((task) => (
                            <li key={task.id} className="rounded-box border border-base-300 p-4 min-w-0">
                                <Link
                                    className="link link-primary text-sm font-semibold break-words"
                                    to={`/autopilot/${encodeURIComponent(task.id)}`}
                                >
                                    {task.goal}
                                </Link>
                                <div className="flex flex-wrap items-center gap-2 mt-2">
                                    <span className="badge badge-outline badge-sm">{task.state}</span>
                                    <span className="text-xs opacity-70">
                                        {autopilotPlanningModeLabel(task.planning_mode)} · plan {task.plan_version}
                                    </span>
                                </div>
                                <p className="text-xs opacity-70 mt-2 break-words">
                                    {task.backend_id} · {new Date(task.updated_at).toLocaleString()}
                                </p>
                            </li>
                        ))}
                    </ul>
                    <div className="flex flex-wrap gap-2">
                        <button
                            className="btn btn-sm"
                            disabled={offset === 0 || tasks.isFetching}
                            onClick={() => setOffset((previous) => Math.max(0, previous - 50))}
                        >
                            Previous tasks
                        </button>
                        <button
                            className="btn btn-sm"
                            disabled={!tasks.data || tasks.data.length < 50 || offset >= 1000000 || tasks.isFetching}
                            onClick={() => setOffset((previous) => previous + 50)}
                        >
                            Next tasks
                        </button>
                        <button
                            className="btn btn-ghost btn-sm"
                            disabled={tasks.isFetching}
                            onClick={() => {
                                void tasks.refetch();
                            }}
                        >
                            Refresh tasks
                        </button>
                    </div>
                </section>
            </div>
        </div>
    );
}
